// Package record 管理本地录像、定时计划和保留策略。
package record

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

const (
	// 覆盖源注册、RTSP 握手、探测和等待首个关键帧。前端请求上限 20 秒，
	// 另留 3 秒让 FFmpeg 在取消时封装当前分片。
	recordStartupTimeout = 16 * time.Second
	recordVideoTimeout   = 20 * time.Second
)

var (
	errFirstFrameTimeout = errors.New("等待录像首帧超时")
	errNoVideoFrame      = errors.New("未收到视频帧，请检查录像源和 FFmpeg")
	errVideoStalled      = errors.New("录像画面已中断，请检查视频源")
)

type RecordOptions struct {
	Profile  string        `json:"profile,omitempty"`
	Audio    bool          `json:"audio"`
	Duration time.Duration `json:"duration_ms,omitempty"`
}

type recording struct {
	cancel    context.CancelFunc
	done      chan struct{}
	kind      string
	prefix    string
	ready     bool
	takenOver bool      // 事件录像在定时窗口开始后继续写入，撤销原延录截止时间。
	expired   bool      // 延录到期或已手动停止，正在封口，不能续期或转为定时录像。
	deadline  time.Time // 由 Recorder.mu 保护，首帧后才开始计时。
}

type Recorder struct {
	subSource     func(string) string
	safety        *control.SafetyState
	mu            sync.Mutex
	lookup        func(string) protocol.Adapter
	relay         *protocol.Go2RTCClient
	config        model.RecordConfig
	active        map[string]*recording
	buffers       map[string]*eventBuffer
	bufferParent  context.Context
	failures      map[string]string
	audioWarnings map[string]string
	plans         map[string]model.RecordingPlan
	schedules     map[string]Schedule
	planChanged   chan struct{}
	pausedUntil   map[string]time.Time
	plansFile     string
}

func validProfile(profile string) bool {
	return profile == "" || profile == "main" || profile == "sub"
}

func (r *Recorder) SetSubSource(resolve func(string) string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.subSource = resolve
}

func NewRecorder(adapters map[string]protocol.Adapter, safety *control.SafetyState, config model.RecordConfig) *Recorder {
	return &Recorder{
		lookup:        func(id string) protocol.Adapter { return adapters[id] },
		safety:        safety,
		config:        config,
		active:        make(map[string]*recording),
		buffers:       make(map[string]*eventBuffer),
		failures:      make(map[string]string),
		audioWarnings: make(map[string]string),
		plans:         make(map[string]model.RecordingPlan),
		schedules:     make(map[string]Schedule),
		planChanged:   make(chan struct{}, 1),
		pausedUntil:   make(map[string]time.Time),
	}
}

// SetLookup 由 Hub 注入带读锁的查找函数，避免直接读取变化中的设备表。
func (r *Recorder) SetLookup(lookup func(string) protocol.Adapter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lookup = lookup
}

// SetRelay 注入本地 go2rtc。带认证的源只通过内存注册，避免凭据进入 FFmpeg 进程参数。
func (r *Recorder) SetRelay(relay *protocol.Go2RTCClient) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.relay = relay
}

func (r *Recorder) UpdateSettings(dir string, days, maxGB int) {
	r.mu.Lock()
	if strings.TrimSpace(dir) != "" {
		r.config.Dir = dir
	}
	if days > 0 {
		r.config.Days = days
	}
	if maxGB > 0 {
		r.config.MaxGB = maxGB
	}
	r.mu.Unlock()
	r.RefreshBuffers()
}

func (r *Recorder) SetDir(dir string) { r.UpdateSettings(dir, 0, 0) }

func (r *Recorder) Config() model.RecordConfig {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.config
}

func (r *Recorder) Start(ctx context.Context, id string, opts RecordOptions) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	return r.start(ctx, id, opts, "manual")
}

// StartInternal 仅供移动侦测联动。定时录像与它共用自动化和录像开关。
func (r *Recorder) StartInternal(ctx context.Context, id string, opts RecordOptions) error {
	return r.start(ctx, id, opts, "motion")
}

func (r *Recorder) allowedLocked(id, kind string, now time.Time) bool {
	if !r.safety.RecordEnabled() {
		return false
	}
	if plan, ok := r.plans[id]; ok && !plan.Enabled {
		return false
	}
	if kind == "motion" && (r.plans[id].DisableEvents || r.schedules[id].active(now)) {
		return false
	}
	if kind == "manual" {
		return true
	}
	if !r.safety.AutomationEnabled() {
		return false
	}
	return kind != "schedule" || (r.schedules[id].active(now) && !now.Before(r.pausedUntil[id]))
}

// 在解析源之前就登记任务，这样关闭开关、移除设备及取消请求都能撤销启动中的录像。
func (r *Recorder) start(ctx context.Context, id string, opts RecordOptions, kind string) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validDeviceID(id) {
		return model.ErrNotFound
	}
	if opts.Duration < 0 {
		return fmt.Errorf("%w: 录像时长不能为负数", model.ErrUnsupported)
	}
	r.mu.Lock()
	lookup, relay, subSource := r.lookup, r.relay, r.subSource
	r.mu.Unlock()
	adapter := lookup(id)
	if adapter == nil || adapter.Device() == nil {
		return model.ErrNotFound
	}
	if !adapter.Device().Enabled {
		return model.ErrDisabled
	}
	if !adapter.Device().Capabilities.Record {
		return model.ErrUnsupported
	}
	provider, ok := adapter.(protocol.SourceProvider)
	if !ok {
		return model.ErrUnsupported
	}

	r.mu.Lock()
	if !r.allowedLocked(id, kind, time.Now()) {
		r.mu.Unlock()
		return model.ErrDisabled
	}
	if r.active[id] != nil {
		r.mu.Unlock()
		return model.ErrConflict
	}
	cfg := r.config
	plan := r.plans[id]
	profile := opts.Profile
	if profile == "" {
		profile = plan.Profile
	}
	if !validProfile(profile) {
		r.mu.Unlock()
		return model.ErrUnsupported
	}
	audio := opts.Audio || plan.Audio
	if audio && !cfg.Audio && !(plan.Audio && plan.TemporaryAudio) {
		r.mu.Unlock()
		return fmt.Errorf("%w: 录制音频需在配置中单独开启", model.ErrDisabled)
	}
	runCtx, stop := context.WithCancelCause(context.Background())
	cancel := func() { stop(nil) }
	item := &recording{cancel: cancel, done: make(chan struct{}), kind: kind,
		prefix: time.Now().Format("20060102_150405") + "_" + rand.Text()[:12] + "_"}
	r.active[id] = item
	previous := r.buffers[id]
	if kind == "schedule" && previous != nil && r.finishingEventLocked(previous, time.Now()) {
		previous = nil
	}
	delete(r.failures, id)
	delete(r.audioWarnings, id)
	r.mu.Unlock()
	if previous != nil {
		previous.cancel()
		<-previous.done
	}

	// 有首帧后录像生命周期独立于 HTTP 请求。启动失败或等待中断时始终收回子进程。
	release := context.AfterFunc(ctx, cancel)
	defer release()
	startup, stopStartup := context.WithTimeout(runCtx, recordStartupTimeout)
	defer stopStartup()
	started := false
	defer func() {
		if !started {
			r.finish(id, item, result)
		}
	}()
	if lookup(id) != adapter {
		return model.ErrNotFound
	}
	source, err := recordingInput(startup, provider, relay, subSource, id, profile, audio)
	if startup.Err() != nil {
		return startupFailure(startup)
	}
	if err != nil {
		return err
	}
	segment := cfg.SegmentSeconds
	if plan.SegmentMinutes > 0 {
		segment = plan.SegmentMinutes * 60
	}
	bounded := kind == "motion" && segment >= int(maxEventClip/time.Second)
	if bounded {
		segment = 300 // 默认短事件只写一个临时文件，结束时直接改名。
	}
	args, err := recordArgs(source, item.prefix, segment, audio)
	if err != nil {
		return err
	}
	dir, err := prepareDirectory(cfg.Dir, id)
	if startup.Err() != nil {
		return startupFailure(startup)
	}
	if err != nil {
		return err
	}
	var post *postArchive
	if bounded {
		post, err = newPostArchive(dir)
		if err != nil {
			return errPostArchive
		}
		defer func() {
			if !started {
				post.close()
			}
		}()
		args = postArgs(args)
	}
	cmd := exec.CommandContext(runCtx, "ffmpeg", args...)
	// 以设备目录为工作目录，避免路径中的 % 被分片器解析为格式串。
	cmd.Dir = dir
	firstName := item.prefix + "000000.mp4"
	var manifest io.ReadCloser
	if post != nil {
		cmd.Dir, firstName = post.tmp, "part000000000.mp4"
		manifest, err = cmd.StderrPipe()
		if err != nil {
			return errPostArchive
		}
	}
	cmd.Env = recordEnv()
	// stderr 可能包含源地址和认证信息，禁止输出到日志或接口。
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return errors.New("无法创建录像控制管道")
	}
	progress, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return errors.New("无法获取录像进度")
	}
	cmd.Cancel = func() error { _, err := stdin.Write([]byte("q\n")); return err }
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		stdin.Close()
		progress.Close()
		return errors.New("录像进程无法启动，请检查 FFmpeg 安装和权限")
	}
	started = true
	var sealed chan error
	if post != nil {
		sealed = make(chan error, 1)
		go func() {
			err := post.collect(manifest)
			if err != nil {
				stop(errPostArchive)
				_, _ = io.Copy(io.Discard, manifest)
			}
			sealed <- err
		}()
	}
	firstFrame := make(chan struct{})
	inspectAudio := func() string {
		warning := recordingAudioWarning(cmd.Dir, firstName)
		r.mu.Lock()
		if r.active[id] == item && (opts.Audio || r.plans[id].Audio) {
			r.audioWarnings[id] = warning
		}
		r.mu.Unlock()
		return warning
	}
	go func() {
		var retryAudio bool
		watchVideoProgress(progress, func() {
			r.mu.Lock()
			item.ready = true
			if b := r.buffers[id]; item.kind == "schedule" && b != nil && !b.trigger.IsZero() {
				b.handoff = time.Now()
			}
			r.mu.Unlock()
			close(firstFrame)
			if audio {
				retryAudio = inspectAudio() == audioUnknown
			}
		}, func() { stop(errVideoStalled) })
		var sealErr error
		if sealed != nil {
			sealErr = <-sealed
		}
		_ = cmd.Wait()
		err := context.Cause(runCtx)
		if err == nil {
			err = errNoVideoFrame
			if item.ready {
				err = errors.New("录像中断，请检查视频源、编码和存储空间")
			}
			// finish 也会取消启动上下文。先保留真实原因，避免进程提前退出
			// 与 item.done 同时唤醒调用方时误报总开关被关闭。
			stop(err)
		} else if errors.Is(err, context.Canceled) {
			err = nil
		}
		// 首帧进度可能先于文件头刷盘。此时封口后再确认一次。
		if retryAudio {
			inspectAudio()
		}
		if post != nil {
			if post.close() != nil || sealErr != nil {
				err = errPostArchive
			}
		}
		InvalidateStorageUsage(cfg.Dir, dir)
		r.finish(id, item, err)
	}()
	select {
	case <-firstFrame:
		if !release() || runCtx.Err() != nil || ctx.Err() != nil {
			cancel()
			<-item.done
			return startupFailure(runCtx)
		}
		if opts.Duration > 0 {
			r.stopAfter(item, opts.Duration)
		}
		return nil
	case <-item.done:
		return startupFailure(runCtx)
	case <-startup.Done():
		err := startupFailure(startup)
		stop(err)
		<-item.done
		return err
	}
}

func (r *Recorder) stopAfter(item *recording, duration time.Duration) {
	r.mu.Lock()
	if item.takenOver || item.expired {
		r.mu.Unlock()
		return
	}
	item.deadline = time.Now().Add(duration)
	timer := time.NewTimer(duration)
	r.mu.Unlock()
	go func() {
		defer timer.Stop()
		for {
			select {
			case <-timer.C:
				r.mu.Lock()
				if item.deadline.IsZero() {
					r.mu.Unlock()
					return
				}
				left := time.Until(item.deadline)
				if left <= 0 {
					item.deadline = time.Time{}
					item.expired = true
					r.mu.Unlock()
					item.cancel()
					return
				}
				r.mu.Unlock()
				timer.Reset(left)
			case <-item.done:
				return
			}
		}
	}()
}

func recordEnv() []string {
	env := []string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func startupFailure(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errFirstFrameTimeout
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return model.ErrDisabled
}

// 音频、RTCP 或重复的进度报告仍可能在视频断流后持续到达。
// 仅递增的输出视频帧能延长等待期限。超时后结束本次录像，不额外发起录制。
func watchVideoProgress(progress io.Reader, ready, stalled func()) {
	scanner := bufio.NewScanner(progress)
	var last int64
	var timer *time.Timer
	for scanner.Scan() {
		value, ok := strings.CutPrefix(scanner.Text(), "frame=")
		if !ok {
			continue
		}
		frames, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || frames <= last {
			continue
		}
		last = frames
		if timer == nil {
			timer = time.AfterFunc(recordVideoTimeout, stalled)
			defer timer.Stop()
			ready()
		} else if !timer.Reset(recordVideoTimeout) {
			// 已超时，接下来只排空 FFmpeg 退出时写入的进度。
			timer.Stop()
			_, _ = io.Copy(io.Discard, progress)
			return
		}
	}
}

func recordingInput(ctx context.Context, provider protocol.SourceProvider, relay *protocol.Go2RTCClient, subSource func(string) string, id, profile string, audio bool) (string, error) {
	if native, ok := provider.(protocol.NativeProvider); ok {
		src, err := native.MediaInput(ctx, profile)
		if err != nil {
			return "", errors.New("无法打开设备原生录像源，请检查网络、通道和设备权限")
		}
		return src, nil
	}
	var source string
	var err error
	relayID := id
	if profile == "sub" {
		if subSource != nil {
			source = subSource(id)
		}
		if source == "" {
			return "", fmt.Errorf("%w: 未配置有效的 RTSP 子码流", model.ErrUnsupported)
		}
		relayID = ".camera-hub-sub-" + id
	} else if selectable, ok := provider.(protocol.RecordingSourceProvider); ok {
		source, err = selectable.RecordingSource(ctx, audio)
	} else {
		source, err = provider.SourceURL(ctx)
	}
	if err != nil || ctx.Err() != nil {
		return "", errors.New("无法获取录像源，请检查设备和媒体服务")
	}
	return recordSource(ctx, relay, relayID, source)
}

func recordSource(ctx context.Context, relay *protocol.Go2RTCClient, id, source string) (string, error) {
	u, err := url.Parse(source)
	if err != nil || u.Hostname() == "" {
		return "", errors.New("录像源地址无效")
	}
	switch u.Scheme {
	case "rtsp", "rtsps", "http", "https", "rtmp", "rtmps":
	default:
		return "", errors.New("不支持的录像源协议")
	}
	if u.User == nil && u.RawQuery == "" && u.Fragment == "" {
		return source, nil
	}
	if relay == nil || !relay.MemoryOnly || relay.EnsureStream(ctx, id, source) != nil {
		return "", errors.New("带认证的录像源需要本地媒体服务")
	}
	return relay.RelayURL(id)
}

func recordArgs(source, prefix string, segment int, audio bool) ([]string, error) {
	return segmentArgs(source, prefix, segment, audio, false)
}

func segmentArgs(source, prefix string, segment int, audio, rolling bool) ([]string, error) {
	u, err := url.Parse(source)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("录像源地址无效")
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-nostats"}
	if rolling {
		args = append(args, "-nostdin", "-analyzeduration", "1500000", "-probesize", "2097152")
	} else {
		args = append(args, "-progress", "pipe:1")
	}
	switch u.Scheme {
	case "rtsp", "rtsps":
		tracks := "video"
		if audio {
			tracks = "video+audio"
		}
		args = append(args, "-rtsp_transport", "tcp", "-timeout", "15000000", "-allowed_media_types", tracks)
	case "http", "https", "rtmp", "rtmps":
		args = append(args, "-rw_timeout", "15000000")
	default:
		return nil, errors.New("不支持的录像源协议")
	}
	if segment <= 0 {
		segment = 300
	}
	args = append(args, "-fflags", "+discardcorrupt+genpts", "-i", source, "-map", "0:v:0", "-c:v", "copy")
	if audio {
		// G.711 等摄像头音频需转为 MP4 兼容的 AAC，未开启时不映射任何音频。
		args = append(args, "-map", "0:a:0?", "-c:a", "aac", "-max_interleave_delta", "1500000")
	} else {
		args = append(args, "-an")
	}
	args = append(args, "-f", "segment", "-segment_format", "mp4",
		"-segment_format_options", "movflags=+frag_keyframe+empty_moov+default_base_moof",
		"-segment_time", strconv.Itoa(segment), "-reset_timestamps", "1")
	if rolling {
		// 与仅事后事件保持一致。B 帧负 DTS 不应增加首段缓存时长或拼接间隔。
		return append(args, "-avoid_negative_ts", "disabled", "-segment_list", "pipe:1", "-segment_list_type", "csv", "part%09d.mp4"), nil
	}
	return append(args, prefix+"%06d.mp4"), nil
}

func (r *Recorder) finish(id string, item *recording, err error) {
	item.cancel()
	r.mu.Lock()
	if r.active[id] == item {
		delete(r.active, id)
		if item.kind == "schedule" && !r.schedules[id].active(time.Now()) {
			select {
			case r.planChanged <- struct{}{}:
			default:
			}
		}
		if err != nil && !errors.Is(err, model.ErrDisabled) {
			r.failures[id] = err.Error()
		}
	}
	r.mu.Unlock()
	close(item.done)
}

func (r *Recorder) Stop(ctx context.Context, id string) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	item := r.active[id]
	// 窗口刚开始时，调度器可能尚未将事件任务接管。停录与接管在锁内
	// 使用同一时刻判断，防止取消中的任务被接管，或封口后立即重启。
	now := time.Now()
	if item != nil && (item.kind == "schedule" || (item.kind == "motion" && r.allowedLocked(id, "schedule", now))) {
		r.pausedUntil[id] = r.schedules[id].endOfWindow(now)
		if item.kind == "motion" {
			item.expired = true
			item.deadline = time.Time{}
		}
	}
	r.mu.Unlock()
	if item != nil {
		item.cancel()
		// 请求超时只结束调用方等待。封口期间仍由原任务持有设备并保留原片。
		select {
		case <-item.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (r *Recorder) StopInternal(id string) {
	r.mu.Lock()
	item := r.active[id]
	buf := r.buffers[id]
	r.mu.Unlock()
	if buf != nil {
		buf.cancel()
		<-buf.done
	}
	if item != nil {
		item.cancel()
		<-item.done
	}
}

func (r *Recorder) ForceStopAll() {
	r.mu.Lock()
	var buffers []*eventBuffer
	for _, buf := range r.buffers {
		buf.cancel()
		buffers = append(buffers, buf)
	}
	items := make([]*recording, 0, len(r.active))
	for _, item := range r.active {
		items = append(items, item)
		item.cancel()
	}
	r.mu.Unlock()
	for _, buf := range buffers {
		<-buf.done
	}
	for _, item := range items {
		<-item.done
	}
}

type Status struct {
	AudioWarning    string `json:"audio_warning,omitempty"`
	Buffering       bool   `json:"buffering,omitempty"`
	BufferedSeconds int    `json:"buffered_seconds,omitempty"`
	EventPending    bool   `json:"event_pending,omitempty"`
	Partial         bool   `json:"partial_window,omitempty"`
	Active          bool   `json:"recording"`
	Starting        bool   `json:"starting"`
	Kind            string `json:"kind,omitempty"`
	Failure         string `json:"error,omitempty"`
}

func (r *Recorder) Status(id string) Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	if item := r.active[id]; item != nil {
		b := r.buffers[id]
		return Status{Active: item.ready, Starting: !item.ready, Kind: item.kind, AudioWarning: r.audioWarnings[id], EventPending: b != nil && !b.trigger.IsZero()}
	}
	if b := r.buffers[id]; b != nil {
		return Status{Buffering: true, BufferedSeconds: b.seconds, EventPending: !b.trigger.IsZero(), Partial: b.partial, Failure: r.failures[id], AudioWarning: r.audioWarnings[id]}
	}
	return Status{Failure: r.failures[id], AudioWarning: r.audioWarnings[id]}
}

func (r *Recorder) IsRecording(id string) bool { return r.Status(id).Active }

// IsWriting 仅保护当前分片。在下一个文件出现后，上一个分片可回放或按策略清理。
func (r *Recorder) IsWriting(dir, id, name string) bool {
	r.mu.Lock()
	item := r.active[id]
	r.mu.Unlock()
	if item == nil || !strings.HasPrefix(name, item.prefix) {
		return false
	}
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, item.prefix), ".mp4"))
	if err != nil {
		return true
	}
	_, err = os.Lstat(filepath.Join(dir, id, fmt.Sprintf("%s%06d.mp4", item.prefix, n+1)))
	return err != nil
}
