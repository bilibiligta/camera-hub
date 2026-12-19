package control

import (
	"context"
	"sync"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// 本文件落实：SEC-ACT-01（人工实时会话）、SEC-ACT-02（冷启动停用）、
// ACT-06/ACT-08（push-to-talk 超时自动结束并显式释放音频链路）、
// ACT-04（与云台共享控制锁）、SEC-WAF-01（一键安全停强制结束）。

// TalkStatus 是对讲状态，供 Web UI 显示"对讲中/已结束"。
type TalkStatus struct {
	Active    bool      `json:"active"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

type talkState struct {
	sessionID string
	expiresAt time.Time
	timer     *time.Timer
}

// TalkController 是对讲的唯一入口。默认关闭，且只能人工实时发起。
type TalkController struct {
	adapters map[string]protocol.Adapter
	safety   *SafetyState
	config   model.SafetyConfig
	control  *ControlLock

	mu      sync.Mutex
	active  map[string]*talkState
}

// NewTalkController 构造对讲控制器。
func NewTalkController(adapters map[string]protocol.Adapter, safety *SafetyState, config model.SafetyConfig, control *ControlLock) *TalkController {
	if control == nil {
		control = &ControlLock{}
	}
	return &TalkController{
		adapters: adapters,
		safety:   safety,
		config:   config,
		control:  control,
		active:   make(map[string]*talkState),
	}
}

// Start 发起一次 push-to-talk 会话。
// 会话超时后自动结束；结束时显式调用 adapter.Talk(false) 释放音频链路。
func (c *TalkController) Start(ctx context.Context, deviceID string) error {
	session, err := RequireHumanSession(ctx)
	if err != nil {
		return err
	}
	if !c.safety.TalkEnabled() {
		return model.ErrDisabled
	}
	adapter, ok := c.adapters[deviceID]
	if !ok || adapter == nil {
		return model.ErrNotFound
	}
	if !adapter.Device().Capabilities.Talk {
		return model.ErrUnsupported
	}

	// 与云台共享控制锁，杜绝多控制源并发冲突。
	if !c.control.TryAcquire() {
		return model.ErrConflict
	}
	c.mu.Lock()
	if _, exists := c.active[deviceID]; exists {
		c.mu.Unlock()
		c.control.Release()
		return model.ErrConflict
	}
	c.mu.Unlock()

	if err := adapter.Talk(ctx, true); err != nil {
		c.control.Release()
		return err
	}
	duration := c.config.TalkMaxDuration()
	expiresAt := time.Now().Add(duration)
	timer := time.AfterFunc(duration, func() {
		c.stopInternal(deviceID)
	})
	c.mu.Lock()
	c.active[deviceID] = &talkState{
		sessionID: session.SessionID,
		expiresAt: expiresAt,
		timer:     timer,
	}
	c.mu.Unlock()
	return nil
}

// Stop 由人工会话显式结束对讲。
func (c *TalkController) Stop(ctx context.Context, deviceID string) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	c.stopInternal(deviceID)
	return nil
}

// Status 返回对讲当前状态。
func (c *TalkController) Status(deviceID string) TalkStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, ok := c.active[deviceID]
	if !ok {
		return TalkStatus{}
	}
	return TalkStatus{Active: true, ExpiresAt: state.expiresAt}
}

// stopInternal 是安全内部结束路径，不要求会话（超时与安全停都会走这里）。
func (c *TalkController) stopInternal(deviceID string) {
	c.mu.Lock()
	state, ok := c.active[deviceID]
	if ok {
		delete(c.active, deviceID)
	}
	c.mu.Unlock()
	if !ok {
		return
	}
	if state.timer != nil {
		state.timer.Stop()
	}
	adapter, ok := c.adapters[deviceID]
	if ok && adapter != nil {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = adapter.Talk(releaseCtx, false) // 显式释放音频链路，避免残留拾音
		cancel()
	}
	c.control.Release()
}

// ForceStopAll 供一键安全停调用：无条件结束所有对讲会话。
func (c *TalkController) ForceStopAll() {
	c.mu.Lock()
	ids := make([]string, 0, len(c.active))
	for id := range c.active {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	for _, id := range ids {
		c.stopInternal(id)
	}
}
