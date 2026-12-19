// Package record 负责本地分片录像与保留策略。
// 默认不录制音频；录像目录最小权限；容量与天数双重配额。
package record

import (
	"context"
	"fmt"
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

// RecordOptions 是一次录像请求的选项。
type RecordOptions struct {
	// Audio 为 true 时必须同时满足 config.Audio 显式开启（默认关闭）。
	Audio bool `json:"audio"`
	// Duration 为 0 表示持续录像直到显式停止；>0 时到期自动停止。
	Duration time.Duration `json:"duration_ms,omitempty"`
}

type recording struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Recorder 管理本地 ffmpeg 录像进程。
type Recorder struct {
	adapters map[string]protocol.Adapter
	safety   *control.SafetyState
	config   model.RecordConfig

	mu      sync.Mutex
	active  map[string]*recording
	plans   map[string]model.RecordingPlan
}

// NewRecorder 构造录像管理器。
func NewRecorder(adapters map[string]protocol.Adapter, safety *control.SafetyState, config model.RecordConfig) *Recorder {
	return &Recorder{
		adapters: adapters,
		safety:   safety,
		config:   config,
		active:   make(map[string]*recording),
		plans:    make(map[string]model.RecordingPlan),
	}
}

// SetPlan 设置某设备的独立录像保留计划。
func (r *Recorder) SetPlan(plan model.RecordingPlan) {
	r.mu.Lock()
	defer r.mu.Unlock()
	plan.DeviceID = strings.TrimSpace(plan.DeviceID)
	if plan.DeviceID != "" {
		r.plans[plan.DeviceID] = plan
	}
}

// Plan 返回某设备的录像计划。
func (r *Recorder) Plan(deviceID string) (model.RecordingPlan, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	plan, ok := r.plans[deviceID]
	return plan, ok
}

// DeletePlan 移除某设备的录像策略（设备删除时清理，避免残留僵尸策略）。
func (r *Recorder) DeletePlan(deviceID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.plans, deviceID)
}

// SetDir 更新录像根路径（recording_path 变化时调用，后续录像写入新目录）。
func (r *Recorder) SetDir(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.config.Dir = dir
}

// Plans 返回所有录像计划快照。
func (r *Recorder) Plans() []model.RecordingPlan {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]model.RecordingPlan, 0, len(r.plans))
	for _, plan := range r.plans {
		out = append(out, plan)
	}
	return out
}

// Start 由人工管理员会话启动录像。
func (r *Recorder) Start(ctx context.Context, deviceID string, opts RecordOptions) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	return r.StartInternal(ctx, deviceID, opts)
}

// StartInternal 是无人工会话的内部启动路径，仅供 MotionRecordSupervisor 在自动化显式启用时调用。
// 它不是执行器，不产生物理动作；但同样受一键安全停与录像开关约束。
func (r *Recorder) StartInternal(ctx context.Context, deviceID string, opts RecordOptions) error {
	if !r.safety.RecordEnabled() {
		return model.ErrDisabled
	}
	adapter, ok := r.adapters[deviceID]
	if !ok || adapter == nil {
		return model.ErrNotFound
	}
	if !adapter.Device().Capabilities.Record {
		return model.ErrUnsupported
	}
	// 默认不录音；只有显式配置开关打开后才允许携带音频（请求或录像计划均可请求）。
	effectiveAudio := opts.Audio
	if plan, exists := r.Plan(deviceID); exists && plan.Audio {
		effectiveAudio = true
	}
	if effectiveAudio && !r.config.Audio {
		return fmt.Errorf("%w: 录制音频需显式开启配置开关", model.ErrUnauthorized)
	}

	provider, ok := adapter.(protocol.SourceProvider)
	if !ok {
		return model.ErrUnsupported
	}
	source, err := provider.SourceURL(ctx)
	if err != nil {
		return err
	}

	r.mu.Lock()
	if _, exists := r.active[deviceID]; exists {
		r.mu.Unlock()
		return model.ErrConflict
	}
	r.mu.Unlock()

	dir := filepath.Join(r.config.Dir, deviceID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("创建录像目录失败: %w", err)
	}
	// umask 可能放宽权限，显式收紧到仅所有者可访问。
	_ = os.Chmod(dir, 0700)

	segment := r.config.SegmentSeconds
	if segment <= 0 {
		segment = 300
	}
	pattern := filepath.Join(dir, "%Y%m%d_%H%M%S.mp4")
	args := []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", source,
		"-c", "copy",
		"-f", "segment",
		"-segment_time", strconv.Itoa(segment),
		"-reset_timestamps", "1",
		"-strftime", "1",
	}
	if !effectiveAudio {
		args = append(args, "-an") // 默认不录制音频
	}
	args = append(args, pattern)

	runCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(runCtx, "ffmpeg", args...)
	// 不把 stdout/stderr 写入平台日志，避免媒体信息或源地址中的凭据泄漏。
	cmd.Stdout = nil
	cmd.Stderr = nil

	item := &recording{cancel: cancel, done: make(chan struct{})}
	r.mu.Lock()
	r.active[deviceID] = item
	r.mu.Unlock()

	go func() {
		defer close(item.done)
		_ = cmd.Run()
		r.mu.Lock()
		if r.active[deviceID] == item {
			delete(r.active, deviceID)
		}
		r.mu.Unlock()
	}()

	if opts.Duration > 0 {
		time.AfterFunc(opts.Duration, func() {
			r.StopInternal(deviceID)
		})
	}
	return nil
}

// Stop 由人工会话停止录像。
func (r *Recorder) Stop(ctx context.Context, deviceID string) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	r.StopInternal(deviceID)
	return nil
}

// StopInternal 是无会话的内部停止路径（超时、移动侦测结束、一键安全停）。
func (r *Recorder) StopInternal(deviceID string) {
	r.mu.Lock()
	item, ok := r.active[deviceID]
	if ok {
		delete(r.active, deviceID)
	}
	r.mu.Unlock()
	if !ok {
		return
	}
	item.cancel()
	<-item.done
}

// ForceStopAll 供一键安全停调用：停止所有录像。
func (r *Recorder) ForceStopAll() {
	r.mu.Lock()
	ids := make([]string, 0, len(r.active))
	for id := range r.active {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	for _, id := range ids {
		r.StopInternal(id)
	}
}

// IsRecording 返回设备是否正在录像。
func (r *Recorder) IsRecording(deviceID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.active[deviceID]
	return ok
}
