package control

import (
	"context"
	"errors"
	"testing"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// stubAdapter 是只用于测试的协议适配器桩，所有执行器方法都不会被真正调用。
type stubAdapter struct {
	device *model.Device
}

func (a *stubAdapter) Device() *model.Device { return a.device }
func (a *stubAdapter) StreamURL(ctx context.Context) (string, error) {
	return "", nil
}
func (a *stubAdapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	return nil
}
func (a *stubAdapter) Audio(ctx context.Context, on bool) error { return nil }
func (a *stubAdapter) Talk(ctx context.Context, on bool) error  { return nil }
func (a *stubAdapter) Events(ctx context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}

func testAdapters() map[string]protocol.Adapter {
	return map[string]protocol.Adapter{
		"dev": &stubAdapter{device: &model.Device{
			ID:           "dev",
			Capabilities: model.Capabilities{PTZ: true, Talk: true, Audio: true},
		}},
	}
}

// TestPTZRequiresHumanSession 验证执行器入口无人工会话时拒绝，且不产生物理动作。
func TestPTZRequiresHumanSession(t *testing.T) {
	controller := NewPTZController(testAdapters(), NewSafetyState(), model.SafetyConfig{}, nil)
	err := controller.Move(context.Background(), "dev", model.PTZCommand{Direction: model.PTZUp})
	if !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("无会话云台调用应被拒绝，实际: %v", err)
	}
	// 有会话但冷启动默认安全态仍应拒绝。
	ctx := WithHumanSession(context.Background(), "admin", model.RoleAdmin)
	if err := controller.Move(ctx, "dev", model.PTZCommand{Direction: model.PTZUp}); !errors.Is(err, model.ErrDisabled) {
		t.Fatalf("冷启动应拒绝云台动作，实际: %v", err)
	}
}

// TestTalkRequiresHumanSession 验证对讲无人工会话时拒绝，且冷启动默认关闭。
func TestTalkRequiresHumanSession(t *testing.T) {
	controller := NewTalkController(testAdapters(), NewSafetyState(), model.SafetyConfig{}, nil)
	if err := controller.Start(context.Background(), "dev"); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("无会话对讲调用应被拒绝，实际: %v", err)
	}
	ctx := WithHumanSession(context.Background(), "admin", model.RoleAdmin)
	if err := controller.Start(ctx, "dev"); !errors.Is(err, model.ErrDisabled) {
		t.Fatalf("冷启动应拒绝对讲，实际: %v", err)
	}
}
