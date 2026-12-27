package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
)

// 服务端即时和定时广播执行器。
//
// 它把「到点的 scheduled 任务」真正播出去，替代此前只能由人工会话在浏览器里回报状态的做法。
// 设计边界（与项目安全规则一致，不得放宽）：
//   - 只执行任务记录里已排期的任务：status=scheduled 且 scheduled_at 已到。事件、算法、MQTT 告警都不会创建或驱动任务。
//   - 安全态由 control.TalkController 统一把守（SafetyState.TalkEnabled()）：一键安全停锁存后整任务失败、不播。
//   - 与人工对讲共用 ControlLock：人工会话占用中的设备跳过并计失败，绝不抢占、不排队。
//   - 音频按 160 字节 / 20 毫秒一帧匀速发送，不突发灌包；单任务总时长上限 300 秒，超时强制停止并置 failed。
//   - 审计只走 recordDiagnostic 与任务 Error 字段，且 Error 一律经 sanitizeBroadcastTaskError；不写流地址、凭据、令牌。
const (
	// 广播按整秒扫描，即时提交和上一任务结束时也唤醒执行器。
	broadcastExecTickInterval = time.Second
	// broadcastExecMissWindow 是允许的扫描/调度抖动窗口。超过它仍未开始的到点任务视为已错过（例如进程停机期间到点），
	// 明确置 failed 并写明原因，不静默跳过、不补播。
	broadcastExecMissWindow = 60 * time.Second
	// broadcastExecMaxDuration 是单个任务的总时长上限（从开始执行计到强制停止）。
	broadcastExecMaxDuration = 300 * time.Second
	// broadcastExecFrameBytes 与 broadcastExecFrameInterval 决定发送节奏：160 字节 = 20 毫秒 @ 8 kHz 单声道 A-law。
	broadcastExecFrameBytes    = 160
	broadcastExecFrameInterval = 20 * time.Millisecond
	// broadcastExecMaxConcurrentDevices 是同一任务内同时播送的设备数上限。
	broadcastExecMaxConcurrentDevices = 4
	// broadcastExecMaxALawBytes 是任务音频的 A-law 字节上限：含段间与结束静音。
	// 更长的音频在准备阶段就拒绝，不浪费一次必然超时的播送。
	broadcastExecMaxALawBytes = 300 * 8000
	// broadcastExecTranscodeTimeout 是单次 ffmpeg 转码的上限。
	broadcastExecTranscodeTimeout = 60 * time.Second
	// broadcastExecALawSilence 是 G.711 A-law 静音字节，用于把音频尾部补齐到整帧。
	broadcastExecALawSilence = 0xD5
)

// 任务级固定原因文案（不含任何地址、凭据或底层错误原文；仍会再过一遍 sanitizeBroadcastTaskError）。
const (
	broadcastExecErrSafety       = "安全态已停用，广播未执行"
	broadcastExecErrMissed       = "已错过执行时间窗，未补播"
	broadcastExecErrTimeout      = "超过时长上限，已强制停止"
	broadcastExecErrAborted      = "服务已停止，广播已中止"
	broadcastExecErrAllFailed    = "全部设备播送失败"
	broadcastExecErrNoDevice     = "任务没有可播送的设备"
	broadcastExecErrNoAudio      = "任务没有音频来源"
	broadcastExecErrTranscode    = "音频转码失败"
	broadcastExecErrAudioTooLong = "音频超过时长上限（300 秒），未播送"
)

var (
	// errBroadcastMediaMissing 表示任务引用的媒体库音频不存在或已被删除。
	errBroadcastMediaMissing = errors.New("音频不存在或已删除")
	// errBroadcastAudioTooLong 表示转码产物超过 A-law 体积上限。
	errBroadcastAudioTooLong = errors.New(broadcastExecErrAudioTooLong)
)

// broadcastExecOptions 给测试留出注入缝；生产路径全部走零值默认值。
type broadcastExecOptions struct {
	// MaxDuration 为 0 时取 broadcastExecMaxDuration。
	MaxDuration time.Duration
	// FrameInterval 为 0 时取 broadcastExecFrameInterval。
	FrameInterval time.Duration
	// FFmpegBin 为空时取 "ffmpeg"。
	FFmpegBin string
	// DecodedALaw 非空时跳过媒体读取、合成与 ffmpeg，直接作为 A-law 原始流（仅测试用）。
	DecodedALaw []byte
	// BeforeClaim 仅测试用：在认领/判定某个到点任务前被调用，用来模拟「扫描完成」与「真正认领」之间
	// 任务被用户取消、被删除或被别处推进的时间窗。生产路径为 nil。
	BeforeClaim func(taskID string)
}

func (o broadcastExecOptions) maxDuration() time.Duration {
	if o.MaxDuration > 0 {
		return o.MaxDuration
	}
	return broadcastExecMaxDuration
}

func (o broadcastExecOptions) frameInterval() time.Duration {
	if o.FrameInterval > 0 {
		return o.FrameInterval
	}
	return broadcastExecFrameInterval
}

func (o broadcastExecOptions) ffmpegBinary() string {
	if name := strings.TrimSpace(o.FFmpegBin); name != "" {
		return name
	}
	return "ffmpeg"
}

// StartBroadcastExecutor 启动服务端定时广播执行器：立即扫描一轮，之后每秒扫描一轮，直到 ctx 被取消。
//
// 本方法不阻塞、不返回错误：内部自起 goroutine，生命周期由调用方持有的 ctx 决定（取消即停止扫描、
// 并中止在途任务）。单轮扫描或单个任务写库失败只记诊断，不会 panic，也不会退出循环。
func (s *Server) StartBroadcastExecutor(ctx context.Context) {
	s.startBroadcastExecutor(ctx, broadcastExecOptions{})
}

func (s *Server) startBroadcastExecutor(ctx context.Context, opt broadcastExecOptions) {
	if s == nil || s.hub == nil || s.hub.Talk() == nil || s.broadcastTasks == nil {
		return
	}
	// 上一进程的在途任务无法续播，避免旧版 pending/running 记录占满名额。
	tasks, err := s.broadcastTasks.list(0)
	if err != nil {
		recordDiagnostic("broadcast", "error", "恢复广播任务失败")
	}
	for _, task := range tasks {
		if task.Status == "running" || task.Status == "pending" {
			s.finishBroadcastTask(task.ID, "failed", 0, len(task.DeviceIDs), broadcastExecErrAborted)
		}
	}
	go s.broadcastLoop(ctx, opt)
}

// 播送串行，扫描独立进行。已在窗口内到点的任务保持 scheduled，直到实际建链前才认领。
// 等待集合只保留本轮仍未执行的任务，取消或删除后不会复活，重启后也不会补播过期任务。
func (s *Server) broadcastLoop(ctx context.Context, opt broadcastExecOptions) {
	timer := time.NewTimer(broadcastExecTickInterval)
	defer timer.Stop()
	var active chan struct{}
	var waiting map[string]bool
	for ctx.Err() == nil {
		now := time.Now()
		due, err := s.dueBroadcastTasks(opt, now, waiting)
		if err == nil {
			waiting = make(map[string]bool, len(due))
			for _, task := range due {
				if ctx.Err() != nil {
					return
				}
				if active == nil {
					if claimed, ok := s.claimBroadcastTask(task.ID); ok {
						active = make(chan struct{})
						go func(done chan struct{}) {
							defer close(done)
							s.runClaimedBroadcast(ctx, opt, &claimed)
						}(active)
						continue
					}
				}
				waiting[task.ID] = true
			}
		}
		timer.Reset(time.Until(now.Truncate(broadcastExecTickInterval).Add(broadcastExecTickInterval)))
		select {
		case <-ctx.Done():
			return
		case <-s.broadcastTasks.wake:
		case <-active:
			active = nil
		case <-timer.C:
		}
	}
}

func (s *Server) dueBroadcastTasks(opt broadcastExecOptions, now time.Time, waiting map[string]bool) ([]broadcastTask, error) {
	tasks, err := s.broadcastTasks.list(0)
	if err != nil {
		recordDiagnostic("broadcast", "error", "扫描定时广播任务失败：读取任务记录出错")
		return nil, err
	}
	slices.Reverse(tasks)
	sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].ScheduledAt < tasks[j].ScheduledAt })
	due := tasks[:0]
	for _, task := range tasks {
		if task.Status != "scheduled" {
			continue
		}
		at, err := time.Parse(time.RFC3339, strings.TrimSpace(task.ScheduledAt))
		if err != nil || at.IsZero() || at.After(now) {
			continue
		}
		if opt.BeforeClaim != nil {
			opt.BeforeClaim(task.ID)
		}
		if !waiting[task.ID] && now.Sub(at) > broadcastExecMissWindow {
			s.failMissedBroadcastTask(task.ID, now)
			continue
		}
		due = append(due, task)
	}
	return due, nil
}

func (s *Server) claimBroadcastTask(id string) (broadcastTask, bool) {
	// update 在同一把锁内复核状态并持久化，不能重新认领已取消、删除或运行中的任务。
	claimed, err := s.broadcastTasks.update(id, broadcastTask{Status: "running"})
	return claimed, err == nil
}

// 单轮同步入口，复用后台循环的筛选、认领和执行逻辑。
func (s *Server) runDueBroadcastTasks(ctx context.Context, opt broadcastExecOptions, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	due, _ := s.dueBroadcastTasks(opt, now, nil)
	for _, task := range due {
		if ctx.Err() != nil {
			return
		}
		if claimed, ok := s.claimBroadcastTask(task.ID); ok {
			s.runClaimedBroadcast(ctx, opt, &claimed)
		}
	}
}

// 在复核状态前注册取消函数，覆盖“已认领但还在排队”和“正在写音频”两个窗口。
func (s *Server) runClaimedBroadcast(ctx context.Context, opt broadcastExecOptions, task *broadcastTask) {
	runCtx, cancel := context.WithCancel(ctx)
	store := s.broadcastTasks
	store.mu.Lock()
	store.cancel[task.ID] = cancel
	store.mu.Unlock()
	defer func() {
		cancel()
		store.mu.Lock()
		delete(store.cancel, task.ID)
		store.mu.Unlock()
	}()
	if current, ok := s.findBroadcastTask(task.ID); ok && current.Status == "running" {
		s.executeBroadcastTask(runCtx, opt, task)
	}
}

// findBroadcastTask 按任务 ID 读取当前记录。
func (s *Server) findBroadcastTask(id string) (broadcastTask, bool) {
	tasks, err := s.broadcastTasks.list(0)
	if err != nil {
		return broadcastTask{}, false
	}
	for _, task := range tasks {
		if task.ID == id {
			return task, true
		}
	}
	return broadcastTask{}, false
}

// failMissedBroadcastTask 把已错过执行时间窗的到点任务明确置 failed（不补播）。
// 判定只作用于「此刻仍是 scheduled 且仍然超窗」的任务：已被用户取消（canceled）、已删除或被别处推进的，
// 一律不碰——用户主动取消是 canceled，不是失败。
func (s *Server) failMissedBroadcastTask(id string, now time.Time) {
	current, ok := s.findBroadcastTask(id)
	if !ok || current.Status != "scheduled" {
		return
	}
	scheduledAt, err := time.Parse(time.RFC3339, strings.TrimSpace(current.ScheduledAt))
	if err != nil || scheduledAt.IsZero() || scheduledAt.After(now) || now.Sub(scheduledAt) <= broadcastExecMissWindow {
		return
	}
	s.finishBroadcastTask(id, "failed", 0, len(broadcastExecDeviceIDs(current.DeviceIDs)), broadcastExecErrMissed)
}

// executeBroadcastTask 执行单个已被认领为 running 的任务：安全检查 → 准备音频 → 逐设备播送 → 按结果置终态。
func (s *Server) executeBroadcastTask(ctx context.Context, opt broadcastExecOptions, task *broadcastTask) {
	ids := broadcastExecDeviceIDs(task.DeviceIDs)
	if len(ids) == 0 {
		s.finishBroadcastTask(task.ID, "failed", 0, 0, broadcastExecErrNoDevice)
		return
	}
	// 整任务安全闸门：读的是与人工对讲、云台同一份安全态。
	if safety := s.hub.Safety(); safety == nil || !safety.TalkEnabled() {
		s.finishBroadcastTask(task.ID, "failed", 0, len(ids), broadcastExecErrSafety)
		return
	}

	runCtx, cancel := context.WithTimeout(ctx, opt.maxDuration())
	defer cancel()

	alaw, err := s.prepareBroadcastALaw(runCtx, *task, opt)
	if err != nil {
		s.finishBroadcastTask(task.ID, "failed", 0, len(ids), "广播音频准备失败："+broadcastExecPrepReason(err, runCtx))
		return
	}
	if len(alaw) == 0 {
		s.finishBroadcastTask(task.ID, "failed", 0, len(ids), "广播音频为空")
		return
	}

	results := make(chan error, len(ids))
	sem := make(chan struct{}, broadcastExecMaxConcurrentDevices)
	owner := "broadcast-task:" + task.ID
	interval := opt.frameInterval()

	var launch sync.WaitGroup
	for _, id := range ids {
		select {
		case sem <- struct{}{}:
		case <-runCtx.Done():
			// 预算已耗尽：则剩下的设备直接记下原因，不再打开新链路。
			results <- runCtx.Err()
			continue
		}
		launch.Add(1)
		go func(id string) {
			defer launch.Done()
			defer func() { <-sem }()
			// 关闭通道后只汇报一次，避免清理异常导致多次发送、阻塞整个队列。
			var result error
			defer func() {
				if recover() != nil {
					result = errors.New("播送异常中止")
				}
				results <- result
			}()
			if result = runCtx.Err(); result != nil {
				return
			}
			talk, err := s.hub.Talk().StartScheduled(runCtx, id, owner)
			if err != nil {
				result = err
				return
			}
			defer s.hub.Talk().StopScheduled(talk)
			result = s.sendBroadcastALaw(runCtx, talk, alaw, interval)
		}(id)
	}
	launch.Wait()
	close(results)

	okCount, failedCount := 0, 0
	timeoutHit := false
	reasonOrder := make([]string, 0, 2)
	reasonCounts := make(map[string]int, 2)
	for err := range results {
		if err == nil {
			okCount++
			continue
		}
		failedCount++
		if errors.Is(err, context.DeadlineExceeded) {
			timeoutHit = true
		}
		reason := broadcastExecDeviceReason(err)
		if _, seen := reasonCounts[reason]; !seen {
			reasonOrder = append(reasonOrder, reason)
		}
		reasonCounts[reason]++
	}
	details := broadcastExecReasonSummary(reasonOrder, reasonCounts)

	switch {
	case timeoutHit:
		s.finishBroadcastTask(task.ID, "failed", okCount, failedCount, broadcastExecErrTimeout)
	case ctx.Err() != nil:
		s.finishBroadcastTask(task.ID, "failed", okCount, failedCount, broadcastExecErrAborted)
	case failedCount == 0:
		s.finishBroadcastTask(task.ID, "done", okCount, 0, "")
	case okCount == 0:
		s.finishBroadcastTask(task.ID, "failed", 0, failedCount, broadcastExecErrAllFailed+"："+details)
	default:
		s.finishBroadcastTask(task.ID, "done", okCount, failedCount, fmt.Sprintf("%d 台失败：%s", failedCount, details))
	}
}

// finishBroadcastTask 把执行结果写回任务记录：Error 一律先过 sanitizeBroadcastTaskError。
func (s *Server) finishBroadcastTask(id, status string, ok, failed int, reason string) {
	patch := broadcastTask{Status: status, OkDevices: ok, FailedDevices: failed}
	if reason != "" {
		patch.Error = sanitizeBroadcastTaskError(reason)
	}
	if _, err := s.broadcastTasks.update(id, patch); err != nil {
		if current, ok := s.findBroadcastTask(id); ok && current.Status == "canceled" {
			return
		}
		recordDiagnostic("broadcast", "error", "写回定时广播任务结果失败："+id)
		return
	}
	// 只记任务 ID、状态与台数；不记设备地址、流地址或任何凭据。
	recordDiagnostic("broadcast", "info", fmt.Sprintf("定时广播任务 %s 结束：%s（成功 %d 台，失败 %d 台）", id, status, ok, failed))
}

// sendBroadcastALaw 以固定节奏播送 A-law 原始流：每 20 毫秒一帧、每帧 160 字节。
// 用绝对时间抵消计时器的微小抖动。写入变慢时最多缩短下一帧间隔的 1/4，避免突发补发。
func (s *Server) sendBroadcastALaw(ctx context.Context, talk *control.ScheduledTalk, alaw []byte, interval time.Duration) error {
	if len(alaw) > broadcastExecMaxALawBytes {
		return errBroadcastAudioTooLong
	}
	block := padBroadcastALaw(alaw)
	if len(block) == 0 {
		return nil
	}
	next := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for offset := 0; offset < len(block); offset += broadcastExecFrameBytes {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		started := time.Now()
		if err := s.hub.Talk().WriteScheduled(ctx, talk, block[offset:offset+broadcastExecFrameBytes]); err != nil {
			return err
		}
		next = next.Add(interval)
		if offset+broadcastExecFrameBytes == len(block) || started.After(next) {
			// 最后一帧始终留足一个完整播放间隔，慢写后也重新对齐。
			next = started.Add(interval)
		} else if earliest := started.Add(interval * 3 / 4); next.Before(earliest) {
			next = earliest
		}
		timer.Reset(time.Until(next))
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

// prepareBroadcastALaw 准备任务要播送的 A-law 原始流：
// media_ids 优先（按序读取媒体库文件，经 ffmpeg 转 8000 Hz 单声道 A-law）；有文字时追加合成语音，最后加静音让设备播放缓冲排空。
func (s *Server) prepareBroadcastALaw(ctx context.Context, task broadcastTask, opt broadcastExecOptions) ([]byte, error) {
	if opt.DecodedALaw != nil {
		return opt.DecodedALaw, nil
	}
	decoded := make([]byte, 0, 8000)
	if len(task.MediaIDs) > 0 {
		for _, raw := range task.MediaIDs {
			id := strings.ToLower(strings.TrimSpace(raw))
			if !validBroadcastMediaID(id) {
				return nil, errBroadcastMediaMissing
			}
			file, _, err := s.broadcastMedia.open(id)
			if err != nil {
				return nil, errBroadcastMediaMissing
			}
			part, err := transcodeBroadcastALaw(ctx, file, opt.ffmpegBinary())
			_ = file.Close()
			if err != nil {
				return nil, err
			}
			if len(decoded)+len(part) > broadcastExecMaxALawBytes {
				return nil, errBroadcastAudioTooLong
			}
			decoded = append(decoded, part...)
		}
		if len(decoded) == 0 {
			return nil, errors.New("广播音频为空")
		}
	}
	text := strings.TrimSpace(task.Text)
	if text == "" {
		if len(decoded) > 0 {
			return finishBroadcastALaw(decoded, nil)
		}
		return nil, errors.New(broadcastExecErrNoAudio)
	}
	voice := strings.TrimSpace(task.Voice)
	if voice == "" {
		voice = "cmn"
	}
	wav, err := synthesize(ctx, voice, text)
	if err != nil {
		if errors.Is(err, errInvalidSpeech) {
			return nil, errInvalidSpeech
		}
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("缺少转码工具 espeak-ng")
		}
		return nil, errors.New("文字转语音失败")
	}
	alaw, err := transcodeBroadcastALaw(ctx, bytes.NewReader(wav), opt.ffmpegBinary())
	if err != nil {
		return nil, err
	}
	if len(alaw) == 0 {
		return nil, errors.New("广播音频为空")
	}
	return finishBroadcastALaw(decoded, alaw)
}

func finishBroadcastALaw(media, speech []byte) ([]byte, error) {
	// 8 kHz 单声道，段间 250ms，结束前保留 1.2s 静音供设备排空缓冲。
	const gap, tail = 2000, 9600
	if len(media) > 0 && len(speech) > 0 {
		media = append(media, bytes.Repeat([]byte{broadcastExecALawSilence}, gap)...)
	}
	if len(media)+len(speech)+tail > broadcastExecMaxALawBytes {
		return nil, errBroadcastAudioTooLong
	}
	media = append(media, speech...)
	return append(media, bytes.Repeat([]byte{broadcastExecALawSilence}, tail)...), nil
}

// broadcastLimitedBuffer 限制转码输出体积，超限时让写入失败，避免长音频撑爆内存。
type broadcastLimitedBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (b *broadcastLimitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		b.over = true
		return 0, errBroadcastAudioTooLong
	}
	return b.buf.Write(p)
}

// transcodeBroadcastALaw 用 ffmpeg 把任意音频输入转成 8000 Hz 单声道 A-law 原始流。
// 错误只回固定中文原因，不透传 stderr（可能含本机路径等细节）。
func transcodeBroadcastALaw(ctx context.Context, input io.Reader, ffmpeg string) ([]byte, error) {
	name := strings.TrimSpace(ffmpeg)
	if name == "" {
		name = "ffmpeg"
	}
	path, err := exec.LookPath(name)
	if err != nil || strings.TrimSpace(path) == "" {
		return nil, errors.New("缺少转码工具 ffmpeg")
	}
	runCtx, cancel := context.WithTimeout(ctx, broadcastExecTranscodeTimeout)
	defer cancel()
	// 与原生媒体转换共用 FFmpeg 的 fd 输入方式。M4A 索引可位于文件末尾，
	// 普通文件需要可回读的标准输入。内存中的合成语音仍走单向管道。
	protocol, source := "pipe", "pipe:0"
	if _, ok := input.(*os.File); ok {
		protocol, source = "fd", "fd:"
	}
	cmd := exec.CommandContext(runCtx, path,
		"-hide_banner", "-loglevel", "error", "-nostdin", "-xerror",
		"-protocol_whitelist", protocol, "-threads", "1", "-filter_threads", "1", "-i", source,
		"-map", "0:a:0", "-vn", "-sn", "-dn",
		"-f", "alaw", "-ar", "8000", "-ac", "1", "pipe:1")
	cmd.Stdin = input
	out := &broadcastLimitedBuffer{max: broadcastExecMaxALawBytes}
	cmd.Stdout = out
	cmd.Stderr = nil // 不保留、不透传转码器输出
	if err := cmd.Run(); err != nil {
		if out.over || errors.Is(err, errBroadcastAudioTooLong) {
			return nil, errBroadcastAudioTooLong
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if runCtx.Err() == context.DeadlineExceeded {
			return nil, errors.New(broadcastExecErrTranscode + "：转码超时")
		}
		return nil, errors.New(broadcastExecErrTranscode)
	}
	if len(out.buf.Bytes()) == 0 {
		return nil, errors.New(broadcastExecErrTranscode)
	}
	return out.buf.Bytes(), nil
}

// padBroadcastALaw 用 A-law 静音补齐到整帧（160 字节），超限由调用方拒绝。
func padBroadcastALaw(raw []byte) []byte {
	rem := len(raw) % broadcastExecFrameBytes
	if rem == 0 {
		return raw
	}
	padded := make([]byte, len(raw)+(broadcastExecFrameBytes-rem))
	copy(padded, raw)
	for i := len(raw); i < len(padded); i++ {
		padded[i] = broadcastExecALawSilence
	}
	return padded
}

// broadcastExecDeviceReason 把设备级错误收敛成不含地址/凭据的固定中文原因。
func broadcastExecDeviceReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "超过时长上限"
	case errors.Is(err, context.Canceled):
		return "广播已中止"
	case errors.Is(err, model.ErrConflict):
		return "设备被人工会话占用，已跳过"
	case errors.Is(err, model.ErrDisabled):
		return "安全态已停用"
	case errors.Is(err, control.ErrScheduledOpen):
		return "音频通道未建立"
	case errors.Is(err, control.ErrScheduledClosed):
		return "音频通道已中断"
	case errors.Is(err, model.ErrUnauthorized):
		return "广播授权被拒绝"
	case errors.Is(err, model.ErrNotFound):
		return "设备不存在或已停用"
	case errors.Is(err, model.ErrUnsupported):
		return "设备不支持对讲"
	default:
		return "播送失败"
	}
}

// broadcastExecPrepReason 把音频准备阶段的错误收敛成任务级原因。
func broadcastExecPrepReason(err error, ctx context.Context) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return broadcastExecErrTimeout
	case errors.Is(err, context.Canceled):
		return broadcastExecErrAborted
	case errors.Is(err, errBroadcastAudioTooLong):
		return broadcastExecErrAudioTooLong
	case errors.Is(err, errBroadcastMediaMissing):
		return errBroadcastMediaMissing.Error()
	default:
		// 准备阶段的其余错误均由本文件生成固定中文文案（缺工具、转码失败、无音频来源等）。
		return err.Error()
	}
}

// broadcastExecReasonSummary 汇总同类原因，例如「设备被人工会话占用，已跳过×2」。
func broadcastExecReasonSummary(order []string, counts map[string]int) string {
	parts := make([]string, 0, len(order))
	for _, reason := range order {
		if counts[reason] > 1 {
			parts = append(parts, fmt.Sprintf("%s×%d", reason, counts[reason]))
			continue
		}
		parts = append(parts, reason)
	}
	return strings.Join(parts, "；")
}

// broadcastExecDeviceIDs 去掉空白设备标识，保持任务里的原始顺序。
func broadcastExecDeviceIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
