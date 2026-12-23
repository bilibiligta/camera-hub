package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
	// broadcastExecTickInterval 是扫描间隔：固定 1 秒，不做时钟对齐；到点任务最多晚一个 tick 被处理，落在两次扫描之间也不会漏。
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
	go func() {
		ticker := time.NewTicker(broadcastExecTickInterval)
		defer ticker.Stop()
		s.runDueBroadcastTasks(ctx, broadcastExecOptions{}, time.Now())
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.broadcastTasks.wake:
				s.runDueBroadcastTasks(ctx, broadcastExecOptions{}, time.Now())
			case <-ticker.C:
				if ctx.Err() != nil {
					return
				}
				s.runDueBroadcastTasks(ctx, broadcastExecOptions{}, time.Now())
			}
		}
	}()
}

// runDueBroadcastTasks 扫描一轮到点任务：先整批认领为 running，再顺序执行。
// 整批认领是关键：同一时刻到点的第二个任务排队等待时不会被误判成「已错过时间窗」。
func (s *Server) runDueBroadcastTasks(ctx context.Context, opt broadcastExecOptions, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	tasks, err := s.broadcastTasks.list(0)
	if err != nil {
		recordDiagnostic("broadcast", "error", "扫描定时广播任务失败：读取任务记录出错")
		return
	}
	// 同一控制锁下按预约时间先后串行播送，同秒任务按提交顺序。
	slices.Reverse(tasks)
	sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].ScheduledAt < tasks[j].ScheduledAt })
	due := make([]broadcastTask, 0, len(tasks))
	for _, task := range tasks {
		if task.Status != "scheduled" {
			continue
		}
		scheduledAt, err := time.Parse(time.RFC3339, strings.TrimSpace(task.ScheduledAt))
		if err != nil || scheduledAt.IsZero() || scheduledAt.After(now) {
			continue
		}
		if now.Sub(scheduledAt) > broadcastExecMissWindow {
			if opt.BeforeClaim != nil {
				opt.BeforeClaim(task.ID)
			}
			s.failMissedBroadcastTask(task.ID, now)
			continue
		}
		if opt.BeforeClaim != nil {
			opt.BeforeClaim(task.ID)
		}
		// 认领前复核：从扫描到真正置 running 之间有时间窗，任务可能已被用户取消、被删除或被别处推进。
		// 只有此刻仍是 scheduled 的任务才允许认领；即使复核后瞬间被取消，update 的状态机也会拒绝 scheduled 以外的转移。
		current, ok := s.findBroadcastTask(task.ID)
		if !ok || current.Status != "scheduled" {
			recordDiagnostic("broadcast", "info", "定时广播任务认领前复核未通过，已跳过："+task.ID)
			continue
		}
		claimed, err := s.broadcastTasks.update(task.ID, broadcastTask{Status: "running"})
		if err != nil {
			// 任务可能刚被人工取消/删除，或被另一处抢先认领；留给下一轮按最新状态处理。
			recordDiagnostic("broadcast", "info", "定时广播任务认领未生效："+task.ID)
			continue
		}
		due = append(due, claimed)
	}
	for i := range due {
		if ctx.Err() != nil {
			// 已认领但还没轮到：明确置 failed，不能把任务悬在 running。
			s.finishBroadcastTask(due[i].ID, "failed", 0, len(broadcastExecDeviceIDs(due[i].DeviceIDs)), broadcastExecErrAborted)
			continue
		}
		s.runClaimedBroadcast(ctx, opt, &due[i])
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

	type outcome struct {
		deviceID string
		err      error
	}
	results := make(chan outcome, len(ids))
	sem := make(chan struct{}, broadcastExecMaxConcurrentDevices)
	owner := "broadcast-task:" + task.ID
	interval := opt.frameInterval()

	var launch sync.WaitGroup
	for _, id := range ids {
		select {
		case sem <- struct{}{}:
		case <-runCtx.Done():
			// 预算已耗尽：则剩下的设备直接记下原因，不再打开新链路。
			results <- outcome{deviceID: id, err: runCtx.Err()}
			continue
		}
		launch.Add(1)
		go func(id string) {
			defer launch.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					results <- outcome{deviceID: id, err: errors.New("播送异常中止")}
				}
			}()
			talk, err := s.hub.Talk().StartScheduled(runCtx, id, owner)
			if err != nil {
				results <- outcome{deviceID: id, err: err}
				return
			}
			defer s.hub.Talk().StopScheduled(talk)
			results <- outcome{deviceID: id, err: s.sendBroadcastALaw(runCtx, talk, alaw, interval)}
		}(id)
	}
	launch.Wait()
	close(results)

	okCount, failedCount := 0, 0
	timeoutHit := false
	reasonOrder := make([]string, 0, 2)
	reasonCounts := make(map[string]int, 2)
	for range ids {
		o := <-results
		if o.err == nil {
			okCount++
			continue
		}
		failedCount++
		if errors.Is(o.err, context.DeadlineExceeded) {
			timeoutHit = true
		}
		reason := broadcastExecDeviceReason(o.err)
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
// 从每帧写入开始计时，避免额外叠加设备写入耗时，也不追补积压帧。
func (s *Server) sendBroadcastALaw(ctx context.Context, talk *control.ScheduledTalk, alaw []byte, interval time.Duration) error {
	block := padBroadcastALaw(alaw)
	if len(block) == 0 {
		return nil
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for offset := 0; offset < len(block); offset += broadcastExecFrameBytes {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		started := time.Now()
		if err := s.hub.Talk().WriteScheduled(ctx, talk, block[offset:offset+broadcastExecFrameBytes]); err != nil {
			return err
		}
		// 每帧之后重新计时：上一帧写慢了只降速，不会把欠下的帧一次补发出去。
		timer.Reset(interval - time.Since(started))
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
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
	cmd := exec.CommandContext(runCtx, path,
		"-hide_banner", "-loglevel", "error", "-nostdin", "-i", "pipe:0",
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

// padBroadcastALaw 把音频截到体积上限内，并用 A-law 静音补齐到整帧（160 字节）。
func padBroadcastALaw(raw []byte) []byte {
	if len(raw) > broadcastExecMaxALawBytes {
		raw = raw[:broadcastExecMaxALawBytes]
	}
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
