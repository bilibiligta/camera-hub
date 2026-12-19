package control

import (
	"context"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// AudioController 是设备声音采集开关的唯一入口。
// 开麦属于隐私敏感操作，同样要求人工管理员会话，并受一键安全停约束。
type AudioController struct {
	adapters map[string]protocol.Adapter
	safety   *SafetyState
}

// NewAudioController 构造声音控制器。
func NewAudioController(adapters map[string]protocol.Adapter, safety *SafetyState) *AudioController {
	return &AudioController{adapters: adapters, safety: safety}
}

// Set 打开/关闭设备声音采集。
func (c *AudioController) Set(ctx context.Context, deviceID string, on bool) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	if !c.safety.AudioEnabled() {
		return model.ErrDisabled
	}
	adapter, ok := c.adapters[deviceID]
	if !ok || adapter == nil {
		return model.ErrNotFound
	}
	if !adapter.Device().Capabilities.Audio {
		return model.ErrUnsupported
	}
	return adapter.Audio(ctx, on)
}

// ForceOffAll 供一键安全停调用：关闭所有设备的声音采集。
func (c *AudioController) ForceOffAll() {
	for _, adapter := range c.adapters {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = adapter.Audio(ctx, false)
		cancel()
	}
}
