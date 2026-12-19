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
	adapters map[string]protocol.Adapter
	safety   *SafetyState
	config   model.SafetyConfig
	control  *ControlLock

	mu            sync.Mutex
	owner         string
	lastDirection model.PTZDirection
	lastAt        time.Time
	timers        map[string]*time.Timer
}

// NewPTZController 构造云台控制器。
func NewPTZController(adapters map[string]protocol.Adapter, safety *SafetyState, config model.SafetyConfig, control *ControlLock) *PTZController {
	if control == nil {
		control = &ControlLock{}
	}
	return &PTZController{
		adapters: adapters,
		safety:   safety,
		config:   config,
		control:  control,
		timers:   make(map[string]*time.Timer),
	}
}

// Move 执行一次云台动作。
// 调用方必须传入人工管理员会话上下文；自动化/算法事件路径无法构造该上下文。
func (c *PTZController) Move(ctx context.Context, deviceID string, cmd model.PTZCommand) error {
	session, err := RequireHumanSession(ctx)
	if err != nil {
		return err
	}
	if !c.safety.PTZEnabled() {
		return model.ErrDisabled
	}
	adapter, ok := c.adapters[deviceID]
	if !ok || adapter == nil {
		return model.ErrNotFound
	}
	if !adapter.Device().Capabilities.PTZ {
		return model.ErrUnsupported
	}
	if !cmd.Direction.Valid() {
		return model.ErrUnsupported
	}

	c.mu.Lock()
	// 已有其他会话正在控制时直接拒绝，避免多源抖动。
	if c.owner != "" && c.owner != session.SessionID {
		c.mu.Unlock()
		return model.ErrConflict
	}
	c.mu.Unlock()

	if !c.control.TryAcquire() {
		return model.ErrConflict
	}
	defer c.control.Release()

	now := time.Now()
	if cmd.Direction != model.PTZStop {
		c.mu.Lock()
		if !c.lastAt.IsZero() && now.Sub(c.lastAt) < c.config.PTZCooldown() {
			c.mu.Unlock()
			return model.ErrRateLimited
		}
		c.mu.Unlock()

		// 单次动作时长硬上限：不接受无限/持续转动，超过上限一律截断。
		duration := time.Duration(cmd.DurationMS) * time.Millisecond
		if duration <= 0 {
			duration = c.config.PTZMaxDuration()
		}
		if duration > c.config.PTZMaxDuration() {
			duration = c.config.PTZMaxDuration()
		}
		// 遵循设备物理限位：速度按配置上限裁剪，禁止越界速度。
		maxSpeed := c.config.PTZMaxX
		if maxSpeed <= 0 {
			maxSpeed = 1
		}
		speed := cmd.Speed
		if speed <= 0 {
			speed = 0.5
		}
		if speed > maxSpeed {
			speed = maxSpeed
		}
		cmd.Speed = speed

		if err := adapter.PTZ(ctx, cmd); err != nil {
			return err
		}
		c.mu.Lock()
		c.owner = session.SessionID
		c.lastDirection = cmd.Direction
		c.lastAt = now
		if old := c.timers[deviceID]; old != nil {
			old.Stop()
		}
		c.timers[deviceID] = time.AfterFunc(duration, func() {
			c.stopInternal(deviceID, session.SessionID)
		})
		c.mu.Unlock()
		return nil
	}

	// 显式停止：属于安全动作，不启动新定时器。
	if err := adapter.PTZ(ctx, cmd); err != nil {
		return err
	}
	c.clearOwner(deviceID, session.SessionID)
	return nil
}

// Stop 由人工会话显式停止当前转动。
func (c *PTZController) Stop(ctx context.Context, deviceID string) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	sessionID := c.owner
	c.mu.Unlock()
	c.stopInternal(deviceID, sessionID)
	return nil
}

// StopAll 由人工会话停止所有正在进行的云台动作（供前端全局停止按钮使用）。
func (c *PTZController) StopAll(ctx context.Context) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	sessionID := c.owner
	ids := make([]string, 0, len(c.timers))
	for id := range c.timers {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	for _, id := range ids {
		c.stopInternal(id, sessionID)
	}
	return nil
}

// stopInternal 是安全内部停止路径，不要求会话（仅用于超时与安全停）。
func (c *PTZController) stopInternal(deviceID, sessionID string) {
	c.mu.Lock()
	if c.owner != "" && c.owner != sessionID {
		c.mu.Unlock()
		return
	}
	adapter, ok := c.adapters[deviceID]
	c.mu.Unlock()
	if !ok || adapter == nil {
		return
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = adapter.PTZ(stopCtx, model.PTZCommand{Direction: model.PTZStop})
	c.clearOwner(deviceID, sessionID)
}

// clearOwner 清理定时器与控制权归属。
func (c *PTZController) clearOwner(deviceID, sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if timer := c.timers[deviceID]; timer != nil {
		timer.Stop()
		delete(c.timers, deviceID)
	}
	if c.owner == sessionID || sessionID == "" {
		c.owner = ""
	}
}

// ForceStopAll 供一键安全停调用：无条件停止所有正在进行的云台动作。
func (c *PTZController) ForceStopAll() {
	c.mu.Lock()
	for deviceID, timer := range c.timers {
		timer.Stop()
		delete(c.timers, deviceID)
	}
	c.owner = ""
	adapters := make(map[string]protocol.Adapter, len(c.adapters))
	for id, adapter := range c.adapters {
		adapters[id] = adapter
	}
	c.mu.Unlock()
	for _, adapter := range adapters {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = adapter.PTZ(ctx, model.PTZCommand{Direction: model.PTZStop})
		cancel()
	}
}
