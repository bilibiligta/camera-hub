package record

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

const maxEventClip = 30 * time.Minute

type eventBuffer struct {
	cancel context.CancelFunc
	done   chan struct{}
	plan   model.RecordingPlan
	base   string
	// 下列状态由 Recorder.mu 保护。start 是尚未归档的起点，trigger 是最后一次告警。
	seconds       int
	start         time.Time
	trigger       time.Time
	archivedUntil time.Time
	handoff       time.Time
	partial       bool
}

type cachePart struct {
	name     string
	from, to time.Duration
}

// RefreshBuffers 使用后台任务的生命周期，网页关闭不会结束预录。
func (r *Recorder) RefreshBuffers() { r.refreshBuffers(nil) }

func (r *Recorder) bufferAllowedLocked(p model.RecordingPlan, now time.Time) bool {
	return p.Enabled && p.EventWindowEnabled && !p.DisableEvents && p.ValidTimes() && p.DefaultEventWindow().EventPreSeconds > 0 &&
		r.active[p.DeviceID] == nil && r.allowedLocked(p.DeviceID, "motion", now) &&
		!r.allowedLocked(p.DeviceID, "schedule", now) && (!p.Audio || p.TemporaryAudio || r.config.Audio)
}

// 定时任务按时启动。原窗口只补到定时录像接手，期间不延长、不新开缓存。
func (r *Recorder) finishingEventLocked(b *eventBuffer, now time.Time) bool {
	id := b.plan.DeviceID
	active := r.active[id]
	return !b.trigger.IsZero() && (active == nil || active.kind == "schedule") &&
		r.allowedLocked(id, "schedule", now) && !r.plans[id].DisableEvents &&
		(!b.plan.Audio || b.plan.TemporaryAudio || r.config.Audio)
}

// 避免为旧版默认允许事件录像的计划静默启动持续取流。仅显式选择预录的设备建立缓存。
func (r *Recorder) refreshBuffers(parent context.Context) {
	now := time.Now()
	r.mu.Lock()
	if parent != nil {
		r.bufferParent = parent
	}
	parent = r.bufferParent
	var wait []<-chan struct{}
	for id, b := range r.buffers {
		p, exists := r.plans[id]
		if !exists || parent == nil || parent.Err() != nil || (!r.bufferAllowedLocked(p, now) && !r.finishingEventLocked(b, now)) ||
			p.DefaultEventWindow() != b.plan || b.base != r.config.Dir {
			b.cancel()
			wait = append(wait, b.done)
		}
	}
	r.mu.Unlock()
	for _, done := range wait {
		<-done
	}
	if parent == nil || parent.Err() != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, p := range r.plans {
		if r.buffers[id] != nil || !r.bufferAllowedLocked(p, now) {
			continue
		}
		ctx, cancel := context.WithCancel(parent)
		b := &eventBuffer{cancel: cancel, done: make(chan struct{}), plan: p.DefaultEventWindow(), base: r.config.Dir}
		r.buffers[id] = b
		delete(r.audioWarnings, id)
		go r.runBuffer(ctx, b)
	}
}

// 采用平台接收时刻。摄像头时钟可能漂移，多次同刻告警只需一个片段。
func (r *Recorder) triggerWindow(ctx context.Context, id string, now time.Time) {
	r.mu.Lock()
	if r.buffers[id] == nil {
		r.mu.Unlock()
		r.refreshBuffers(ctx)
		r.mu.Lock()
	}
	defer r.mu.Unlock()
	b := r.buffers[id]
	if b == nil || !now.After(b.trigger) || !r.bufferAllowedLocked(b.plan, now) {
		return
	}
	if b.trigger.IsZero() {
		b.start = now.Add(-time.Duration(b.plan.EventPreSeconds) * time.Second)
		if b.start.Before(b.archivedUntil) {
			b.start = b.archivedUntil
		}
	}
	b.trigger = now
}

// 每个已封口的分片推进一次窗口。返回可丢弃的媒体时间上界。
func (r *Recorder) advanceWindow(b *eventBuffer, origin time.Time, oldest, latest time.Duration, archive func(time.Duration, time.Duration) error, parts ...cachePart) (time.Duration, error) {
	pre := time.Duration(b.plan.EventPreSeconds) * time.Second
	post := time.Duration(b.plan.EventPostSeconds) * time.Second
	cutoff := latest - pre
	r.mu.Lock()
	b.seconds = min(b.plan.EventPreSeconds, int((latest-oldest)/time.Second))
	delete(r.failures, b.plan.DeviceID)
	// 最后一个关键帧分片可能同时覆盖 30 分钟边界和延录终点。
	// 立即写完已齐的尾段，否则断流后不会再有下一条 CSV 来推进窗口。
	for !b.trigger.IsZero() {
		start := b.start.Sub(origin)
		from := max(start, oldest)
		end := b.trigger.Sub(origin) + post
		if !b.handoff.IsZero() {
			end = min(end, b.handoff.Sub(origin))
		}
		r.mu.Unlock()
		end = eventClipEnd(from, end, latest, parts)
		if latest < end {
			return min(cutoff, start), nil
		}
		if end <= from {
			return 0, errNoVideoFrame
		}
		if err := archive(from, end); err != nil {
			return 0, err
		}
		r.mu.Lock()
		b.partial = from-start > time.Second
		b.archivedUntil = origin.Add(end)
		if b.trigger.Add(post).After(b.archivedUntil) && (b.handoff.IsZero() || b.handoff.After(b.archivedUntil)) {
			b.start = b.archivedUntil
			continue
		}
		b.trigger = time.Time{}
		b.handoff = time.Time{}
		if item := r.active[b.plan.DeviceID]; item != nil && item.kind == "schedule" {
			b.cancel()
		}
		cutoff = min(cutoff, end)
	}
	r.mu.Unlock()
	return cutoff, nil
}

func eventClipEnd(from, end, latest time.Duration, parts []cachePart) time.Duration {
	// 原码复制会回退到关键帧。长事件优先在已封口的片段边界切换，
	// 让下一段从新的关键帧开始，避免前一组画面重复出现在两个文件里。
	limit := from + maxEventClip
	for _, part := range parts {
		if part.to > from {
			// 首个分片的关键帧可能早于请求起点。按其最早时间保守限制长度。
			limit = min(limit, part.from+maxEventClip)
			break
		}
	}
	if end > limit {
		end = limit
		if latest >= limit {
			for i := len(parts) - 1; i >= 0; i-- {
				if parts[i].to <= limit && parts[i].to > from {
					end = parts[i].to
					break
				}
			}
		}
	}
	return end
}

func (r *Recorder) runBuffer(ctx context.Context, b *eventBuffer) {
	id := b.plan.DeviceID
	err := r.captureWindow(ctx, b)
	r.mu.Lock()
	if r.buffers[id] == b {
		delete(r.buffers, id)
		if err != nil && ctx.Err() == nil {
			r.failures[id] = "事件预录中断，请检查视频源、关键帧间隔和存储空间"
		}
	}
	r.mu.Unlock()
	b.cancel()
	close(b.done)
}

var partName = regexp.MustCompile(`^part[0-9]{9,}\.mp4$`)

func parsePart(line string) (cachePart, bool) {
	fields := strings.Split(strings.TrimSpace(line), ",")
	if len(fields) != 3 || !partName.MatchString(fields[0]) {
		return cachePart{}, false
	}
	start, e1 := strconv.ParseFloat(fields[1], 64)
	end, e2 := strconv.ParseFloat(fields[2], 64)
	if e1 != nil || e2 != nil || !(start >= 0 && end > start && end <= float64(math.MaxInt64)/1e9) {
		return cachePart{}, false
	}
	return cachePart{fields[0], time.Duration(start * 1e9), time.Duration(end * 1e9)}, true
}

func (r *Recorder) captureWindow(ctx context.Context, b *eventBuffer) error {
	p := b.plan
	id := p.DeviceID
	r.mu.Lock()
	lookup, relay, sub := r.lookup, r.relay, r.subSource
	r.mu.Unlock()
	adapter := lookup(id)
	provider, ok := adapter.(protocol.SourceProvider)
	if !ok || adapter.Device() == nil || !adapter.Device().Enabled || !adapter.Device().Capabilities.Record {
		return model.ErrDisabled
	}
	setup, stop := context.WithTimeout(ctx, recordStartupTimeout)
	source, err := recordingInput(setup, provider, relay, sub, id, p.Profile, p.Audio)
	stop()
	if err != nil || ctx.Err() != nil {
		return model.ErrDisabled
	}
	// CSV 只在一个分片写完后产生。用它的媒体时间轴拼接，避免读取仍在写入的文件。
	args, err := segmentArgs(source, "", 2, p.Audio, true)
	if err != nil {
		return err
	}
	dir, err := prepareDirectory(b.base, id)
	if err != nil {
		return err
	}
	tmp, cleanup, err := newEventDir(dir)
	if err != nil {
		return err
	}
	defer cleanup()
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(run, "ffmpeg", args...)
	cmd.Dir, cmd.Env = tmp, recordEnv()
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer pipe.Close()
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() { cancel(); _ = pipe.Close(); _ = cmd.Wait() }()
	seal, finishSeal := archiveContext(run)
	defer finishSeal()
	watch := time.AfterFunc(recordStartupTimeout+recordVideoTimeout, cancel)
	defer watch.Stop()
	var parts []cachePart
	var origin time.Time
	scan := bufio.NewScanner(pipe)
	for scan.Scan() {
		if !watch.Reset(recordVideoTimeout) || run.Err() != nil {
			return errVideoStalled
		}
		part, ok := parsePart(scan.Text())
		if !ok || (len(parts) > 0 && part.to <= parts[len(parts)-1].to) {
			return errVideoStalled
		}
		if origin.IsZero() {
			origin = time.Now().Add(-part.to)
			if p.Audio {
				warning := recordingAudioWarning(tmp, part.name)
				r.mu.Lock()
				if r.buffers[id] == b && r.active[id] == nil && r.plans[id].Audio {
					r.audioWarnings[id] = warning
				}
				r.mu.Unlock()
			}
		}
		parts = append(parts, part)
		cutoff, err := r.advanceWindow(b, origin, parts[0].from, part.to, func(from, end time.Duration) error {
			// 合并有独立超时，此时未读分片列表不能视为视频断流。
			if !watch.Stop() {
				return errVideoStalled
			}
			name, err := archiveWindow(seal, tmp, dir, parts, from, end, origin.Add(from))
			if err != nil {
				return err
			}
			if p.Audio {
				warning := archiveAudioWarning(dir, name)
				r.mu.Lock()
				if r.buffers[id] == b && r.active[id] == nil && r.plans[id].Audio {
					r.audioWarnings[id] = warning
				}
				r.mu.Unlock()
			}
			watch.Reset(recordVideoTimeout)
			InvalidateStorageUsage(b.base, dir)
			return nil
		}, parts...)
		if err != nil {
			return err
		}
		for len(parts) > 1 && parts[0].to <= cutoff {
			if err := os.Remove(filepath.Join(tmp, parts[0].name)); err != nil {
				return err
			}
			parts = parts[1:]
		}
	}
	return errVideoStalled
}

// 仅用于已封口分片的本地合并。采集立即停止，长事件的主段与尾段共享 3 秒宽限。
func archiveContext(capture context.Context) (context.Context, context.CancelFunc) {
	job, cancel := context.WithCancel(context.WithoutCancel(capture))
	stop := context.AfterFunc(capture, func() {
		select {
		case <-job.Done():
		case <-time.After(3 * time.Second):
			cancel()
		}
	})
	return job, func() {
		stop()
		cancel()
	}
}

func archiveWindow(ctx context.Context, tmp, dir string, parts []cachePart, from, to time.Duration, stamp time.Time) (string, error) {
	job, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var list strings.Builder
	var offset time.Duration
	for _, p := range parts {
		if p.to <= from || p.from >= to {
			continue
		}
		if !partName.MatchString(p.name) {
			return "", model.ErrUnsupported
		}
		if list.Len() == 0 {
			offset = max(0, from-p.from)
		}
		fmt.Fprintf(&list, "file '%s'\nduration %.6f\n", p.name, (p.to - p.from).Seconds())
	}
	if list.Len() == 0 || to <= from {
		return "", errors.New("预录分片为空")
	}
	listFile := filepath.Join(tmp, "window.ffconcat")
	if err := os.WriteFile(listFile, []byte(list.String()), 0600); err != nil {
		return "", err
	}
	defer os.Remove(listFile)
	sec := func(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 6, 64) }
	args := []string{"-nostdin", "-v", "error", "-f", "concat", "-safe", "1", "-protocol_whitelist", "file"}
	// 带 B 帧的整段从负 DTS 开始，即使 -ss 0 也可能跳过第一个 GOP。
	if offset > 0 {
		args = append(args, "-ss", sec(offset))
	}
	args = append(args, "-i", "window.ffconcat")
	if offset > 0 || to < parts[len(parts)-1].to {
		args = append(args, "-t", sec(to-from))
	}
	args = append(args, "-map", "0:v:0", "-map", "0:a:0?", "-c", "copy", "-movflags", "+faststart", "window.mp4")
	cmd := exec.CommandContext(job, "ffmpeg", args...)
	cmd.Dir, cmd.Env = tmp, recordEnv()
	if err := cmd.Run(); err != nil {
		return "", errors.New("无法合并事件录像")
	}
	if err := job.Err(); err != nil {
		return "", err
	}
	path := filepath.Join(tmp, "window.mp4")
	if err := os.Chmod(path, 0600); err != nil {
		return "", err
	}
	name := stamp.Format("20060102_150405") + "_" + rand.Text()[:12] + "_000000.mp4"
	return name, os.Rename(path, filepath.Join(dir, name))
}
