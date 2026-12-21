package control

import (
	"context"
	"sync"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// 本文件落实：SEC-ACT-01（仅人工会话）、SEC-ACT-02（冷启动停用）、
// ACT-03（单次 ≤2s + 冷却 + 去重 + 物理限位）、ACT-04（控制锁互斥）、
// ACT-05（算法事件不得驱动云台）、SEC-WAF-01（一键安全停可强制停止）。

// PTZController 是云台控制的唯一入口。
type PTZController struct {
	lookup  func(string) protocol.Adapter
	op      sync.Mutex
	safety  *SafetyState
	config  model.SafetyConfig
	control *ControlLock

	active *activePTZ
	lastAt time.Time
}

type activePTZ struct {
	id      string
	adapter protocol.Adapter
	timer   *time.Timer
	owner   string
}

// NewPTZController 构造云台控制器。
func NewPTZController(adapters map[string]protocol.Adapter, safety *SafetyState, config model.SafetyConfig, control *ControlLock) *PTZController {
	if control == nil {
		control = &ControlLock{}
	}
	return &PTZController{
		lookup:  func(id string) protocol.Adapter { return adapters[id] },
		safety:  safety,
		config:  config,
		control: control,
	}
}

// Move 执行一次云台动作。
// 调用方必须传入人工管理员会话上下文；自动化/算法事件路径无法构造该上下文。
func (c *PTZController) Move(ctx context.Context, deviceID string, cmd model.PTZCommand) error {
	session, err := RequireHumanSession(ctx)
	if err != nil {
		return err
	}
	if cmd.Direction == model.PTZStop {
		return c.Stop(ctx, deviceID)
	}
	if !c.op.TryLock() {
		return model.ErrConflict
	}
	defer c.op.Unlock()
	if !c.safety.PTZEnabled() {
		return model.ErrDisabled
	}
	a := c.lookup(deviceID)
	if a == nil {
		return model.ErrNotFound
	}
	if !a.Device().Capabilities.PTZ || !cmd.Direction.Valid() {
		return model.ErrUnsupported
	}
	if !c.control.TryAcquire() {
		return model.ErrConflict
	}
	if !c.lastAt.IsZero() && time.Since(c.lastAt) < c.config.PTZCooldown() {
		c.control.Release()
		return model.ErrRateLimited
	}
	duration := time.Duration(cmd.DurationMS) * time.Millisecond
	if duration <= 0 || duration > c.config.PTZMaxDuration() {
		duration = c.config.PTZMaxDuration()
	}
	limit := c.config.PTZMaxX
	if cmd.Direction == model.PTZUp || cmd.Direction == model.PTZDown {
		limit = c.config.PTZMaxY
	}
	if limit <= 0 || limit > 1 {
		limit = 1
	}
	if cmd.Speed <= 0 {
		cmd.Speed = 0.5
	}
	cmd.Speed = min(cmd.Speed, limit)
	cmd.DurationMS = int(duration.Milliseconds())
	// 控制权保持到实际停止。删除或替换设备后仍对原适配器发停止命令。
	st := &activePTZ{id: deviceID, adapter: a, owner: session.SessionID}
	c.active = st
	c.lastAt = time.Now()
	startCtx, cancel := context.WithTimeout(ctx, duration)
	err = a.PTZ(startCtx, cmd)
	cancel()
	if err != nil || !c.safety.PTZEnabled() || c.lookup(deviceID) != a || ctx.Err() != nil {
		_ = c.stopLocked()
		if err != nil {
			return err
		}
		return model.ErrDisabled
	}
	st.timer = time.AfterFunc(duration-time.Since(c.lastAt), func() {
		c.op.Lock()
		defer c.op.Unlock()
		if c.active == st {
			_ = c.stopLocked()
		}
	})
	return nil
}

// 停止请求排在已发出的移动后，防止快速松手被当成控制冲突。
func (c *PTZController) Stop(ctx context.Context, id string) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	c.op.Lock()
	defer c.op.Unlock()
	if c.active == nil || c.active.id != id {
		return nil
	}
	return c.stopLocked()
}

func (c *PTZController) StopAll(ctx context.Context) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	c.op.Lock()
	defer c.op.Unlock()
	return c.stopLocked()
}

func (c *PTZController) stopLocked() error {
	st := c.active
	if st == nil {
		return nil
	}
	c.active = nil
	if st.timer != nil {
		st.timer.Stop()
	}
	defer c.control.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return st.adapter.PTZ(ctx, model.PTZCommand{Direction: model.PTZStop})
}

func (c *PTZController) ForceStopAll() {
	c.op.Lock()
	defer c.op.Unlock()
	_ = c.stopLocked()
}
func (c *PTZController) SetLookup(f func(string) protocol.Adapter) { c.lookup = f }
func (c *PTZController) CancelDevice(id string) {
	c.op.Lock()
	defer c.op.Unlock()
	if c.active != nil && c.active.id == id {
		_ = c.stopLocked()
	}
}
func (c *PTZController) CancelSession(owner string) {
	c.op.Lock()
	defer c.op.Unlock()
	if c.active != nil && c.active.owner == owner {
		_ = c.stopLocked()
	}
}
