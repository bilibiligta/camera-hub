package api

// 小米云台代理测试：重点验证"执行器只在人工会话下动作"与"最后一步 hold=0 停车"。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// adminContext 构造测试用的人工管理员会话上下文（仅测试注入，生产路径禁止）。
func adminContext() context.Context {
	return control.WithHumanSessionValue(context.Background(), control.HumanSession{
		UserID:   "tester",
		Role:     model.RoleAdmin,
		IssuedAt: time.Now(),
	})
}

func TestXiaomiOperationMapping(t *testing.T) {
	cases := map[model.PTZDirection]int{
		model.PTZLeft:  1,
		model.PTZRight: 2,
		model.PTZUp:    3,
		model.PTZDown:  4,
	}
	for direction, want := range cases {
		got, ok := xiaomiOperation(direction)
		if !ok || got != want {
			t.Fatalf("方向 %s 映射错误: got=%d ok=%v want=%d", direction, got, ok, want)
		}
	}
	for _, direction := range []model.PTZDirection{model.PTZIn, model.PTZOut, model.PTZStop, ""} {
		if _, ok := xiaomiOperation(direction); ok {
			t.Fatalf("方向 %s 不应映射到小米 motor operation", direction)
		}
	}
}

func TestXiaomiPTZMoveRequiresHumanSession(t *testing.T) {
	cfg := model.DefaultConfig().Safety
	p := NewXiaomiPTZProxy(
		&protocol.Go2RTCClient{BaseURL: "http://127.0.0.1:1", HTTP: http.DefaultClient},
		control.NewSafetyState(), cfg,
	)
	// 无人工会话：即使安全开关打开也必须拒绝。
	if err := p.Move(context.Background(), "dev-1", model.PTZLeft, 100); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("无会话应拒绝，实际 err=%v", err)
	}
}

func TestXiaomiPTZMoveRespectsSafetyStop(t *testing.T) {
	cfg := model.DefaultConfig().Safety
	safety := control.NewSafetyState()
	p := NewXiaomiPTZProxy(
		&protocol.Go2RTCClient{BaseURL: "http://127.0.0.1:1", HTTP: http.DefaultClient},
		safety, cfg,
	)
	// 冷启动默认 ptzEnabled=false，人工会话也不能驱动执行器。
	if err := p.Move(adminContext(), "dev-1", model.PTZLeft, 100); !errors.Is(err, model.ErrDisabled) {
		t.Fatalf("安全停/冷启动应拒绝，实际 err=%v", err)
	}
}

func TestXiaomiPTZMoveSendsStepsAndHoldZero(t *testing.T) {
	var mu sync.Mutex
	var operations, holds []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/xiaomi/motor" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		mu.Lock()
		operations = append(operations, query.Get("operation"))
		holds = append(holds, query.Get("hold"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := model.DefaultConfig().Safety
	safety := control.NewSafetyState()
	ctx := adminContext()
	if err := safety.SetPTZ(ctx, true); err != nil {
		t.Fatalf("启用云台失败: %v", err)
	}
	p := NewXiaomiPTZProxy(
		&protocol.Go2RTCClient{BaseURL: srv.URL, HTTP: srv.Client()},
		safety, cfg,
	)
	// 300ms / 150ms = 2 步；最后一步必须 hold=0（释放临时流 = 停车）。
	if err := p.Move(ctx, "dev-1", model.PTZLeft, 300); err != nil {
		t.Fatalf("Move 失败: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(operations) != 2 {
		t.Fatalf("应下发 2 步，实际 %d 步", len(operations))
	}
	for _, op := range operations {
		if op != "1" {
			t.Fatalf("operation 应为 1（左），实际 %s", op)
		}
	}
	if holds[0] != "2" || holds[1] != "0" {
		t.Fatalf("hold 序列应为 [2 0]，实际 %v", holds)
	}
}

func TestXiaomiPTZMoveClampsDurationAndRejectsZoom(t *testing.T) {
	var mu sync.Mutex
	count := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		count++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := model.DefaultConfig().Safety
	safety := control.NewSafetyState()
	ctx := adminContext()
	if err := safety.SetPTZ(ctx, true); err != nil {
		t.Fatalf("启用云台失败: %v", err)
	}
	p := NewXiaomiPTZProxy(
		&protocol.Go2RTCClient{BaseURL: srv.URL, HTTP: srv.Client()},
		safety, cfg,
	)
	// 变焦不属于小米 motor API 能力。
	if err := p.Move(ctx, "dev-1", model.PTZIn, 100); !errors.Is(err, model.ErrUnsupported) {
		t.Fatalf("变焦应拒绝，实际 err=%v", err)
	}
	// 超长时长被截断到 2s（约 13 步），不会无限转动。
	if err := p.Move(ctx, "dev-1", model.PTZRight, 999999); err != nil {
		t.Fatalf("Move 失败: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if count == 0 || count > 20 {
		t.Fatalf("步进次数应被截断，实际 %d", count)
	}
}
