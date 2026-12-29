package control

import (
	"context"
	"errors"
	"testing"

	"camera-hub/internal/model"
)

// TestColdStartSafetyState 验证 SEC-ACT-02：冷启动默认安全态，仅可人工发起对讲。
func TestColdStartSafetyState(t *testing.T) {
	state := NewSafetyState()
	snapshot := state.Snapshot()
	if snapshot.PTZEnabled || !snapshot.TalkEnabled || snapshot.AudioEnabled ||
		snapshot.RecordEnabled || !snapshot.AutomationEnabled {
		t.Fatalf("冷启动应允许联动、手动对讲，保持录像关闭，实际: %+v", snapshot)
	}
	if state.PTZEnabled() || !state.TalkEnabled() || state.AudioEnabled() || state.RecordEnabled() {
		t.Fatal("冷启动状态不正确")
	}
}

// TestSafetyStopLatches 验证一键安全停锁存，且 restore 后仍不自动启用任何能力。
func TestSafetyStopLatches(t *testing.T) {
	state := NewSafetyState()
	ctx := WithHumanSession(context.Background(), "admin", model.RoleAdmin)
	if err := state.SetPTZ(ctx, true); err != nil {
		t.Fatalf("管理员启用云台失败: %v", err)
	}
	if !state.PTZEnabled() {
		t.Fatal("启用后云台应可用")
	}
	state.StopAll()
	if state.AutomationEnabled() || state.Snapshot().AutomationEnabled {
		t.Fatal("安全停期间仍允许事件联动")
	}
	if state.TalkEnabled() {
		t.Fatal("安全停仍可对讲")
	}
	if state.PTZEnabled() {
		t.Fatal("安全停后云台必须关闭")
	}
	if err := state.SetPTZ(ctx, true); !errors.Is(err, model.ErrDisabled) {
		t.Fatalf("安全停锁存期间应拒绝启用，实际: %v", err)
	}
	if err := state.ResetToDefaults(ctx); err != nil {
		t.Fatalf("恢复安全默认失败: %v", err)
	}
	if !state.TalkEnabled() {
		t.Fatal("未恢复人工对讲")
	}
	if !state.AutomationEnabled() || state.RecordEnabled() || !errors.Is(state.SetAutomation(ctx, false), model.ErrUnsupported) {
		t.Fatal("恢复后联动应常开，录像仍受独立许可控制")
	}
	if state.PTZEnabled() {
		t.Fatal("恢复后仍应保持云台关闭，需人工显式启用")
	}
}

// TestRequireHumanSessionRejectsMissing 验证 SEC-ACT-01：无人工会话直接拒绝。
func TestRequireHumanSessionRejectsMissing(t *testing.T) {
	if _, err := RequireHumanSession(context.Background()); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("无会话应返回 ErrUnauthorized，实际: %v", err)
	}
	viewCtx := WithHumanSession(context.Background(), "viewer", model.RoleView)
	if _, err := RequireHumanSession(viewCtx); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("非管理员会话应返回 ErrUnauthorized，实际: %v", err)
	}
}
