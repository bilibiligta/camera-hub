package control

import (
	"context"
	"sync"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// AudioController 是设备声音采集开关的唯一入口。
// 开麦属于隐私敏感操作，要求人工管理员会话并受一键安全停约束；
// 每设备状态由后端维护，供 GET /devices 的 audio_enabled 回读（M-02 静音落后端）。
type AudioController struct {
	lookup func(string) protocol.Adapter
	safety *SafetyState

	mu     sync.RWMutex
	states map[string]bool // deviceID -> 音频采集是否开启；默认 false（静音）
}

// NewAudioController 构造声音控制器。冷启动所有设备默认静音。
func NewAudioController(adapters map[string]protocol.Adapter, safety *SafetyState) *AudioController {
	return &AudioController{
		lookup: func(id string) protocol.Adapter { return adapters[id] },
		safety: safety,
		states: make(map[string]bool),
	}
}

// Set 打开/关闭设备声音采集；成功后更新后端状态，供前端回读。
func (c *AudioController) Set(ctx context.Context, deviceID string, on bool) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	if !c.safety.AudioEnabled() {
		return model.ErrDisabled
	}
	adapter := c.lookup(deviceID)
	if adapter == nil {
		return model.ErrNotFound
	}
	if !adapter.Device().Capabilities.Audio {
		return model.ErrUnsupported
	}
	if err := adapter.Audio(ctx, on); err != nil {
		return err
	}
	c.mu.Lock()
	c.states[deviceID] = on
	c.mu.Unlock()
	return nil
}

// Enabled 返回设备的声音采集状态（默认 false 静音）。
func (c *AudioController) Enabled(deviceID string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.states[deviceID]
}

// Drop 清理设备状态（设备删除时调用）。
func (c *AudioController) Drop(deviceID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.states, deviceID)
}

// ForceOffAll 供一键安全停调用：关闭所有设备的声音采集并复位状态。
func (c *AudioController) ForceOffAll() {
	c.mu.Lock()
	states := c.states
	c.states = make(map[string]bool)
	c.mu.Unlock()
	for id, on := range states {
		if adapter := c.lookup(id); on && adapter != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = adapter.Audio(ctx, false)
			cancel()
		}
	}
}
func (c *AudioController) SetLookup(f func(string) protocol.Adapter) { c.lookup = f }
