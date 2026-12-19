package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"camera-hub/internal/control"
	"camera-hub/internal/gb28181"
	"camera-hub/internal/model"
)

// fakeGB28181Service 是 REST 层测试桩，不启动任何 SIP 服务。
type fakeGB28181Service struct {
	status gb28181.StatusView
	url    string
}

func (f *fakeGB28181Service) Devices() []gb28181.DeviceView { return f.status.Devices }
func (f *fakeGB28181Service) Status() gb28181.StatusView    { return f.status }
func (f *fakeGB28181Service) Play(context.Context, string) (string, error) {
	return f.url, nil
}

// TestGB28181Handlers 验证状态/设备接口与点流接口的安全约束。
func TestGB28181Handlers(t *testing.T) {
	srv := &Server{}
	rec := httptest.NewRecorder()
	srv.handleGB28181Status(rec, httptest.NewRequest(http.MethodGet, "/api/v1/gb28181/status", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未配置国标服务时应 404，实际 %d", rec.Code)
	}

	service := &fakeGB28181Service{
		status: gb28181.StatusView{
			Enabled: true, Running: true, SIPHost: "0.0.0.0", SIPPort: "5060",
			ServerID: "34020000002000000001", Realm: "3402000000", Transport: "udp",
			Devices: []gb28181.DeviceView{},
		},
		url: "http://go2rtc.test/webrtc/gb28181-123",
	}
	srv.SetGB28181(service)

	rec = httptest.NewRecorder()
	srv.handleGB28181Status(rec, httptest.NewRequest(http.MethodGet, "/api/v1/gb28181/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态接口应 200，实际 %d", rec.Code)
	}
	var status gb28181.StatusView
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.SIPPort != "5060" || !status.Enabled || status.ServerID != service.status.ServerID {
		t.Fatalf("状态字段错误: %+v", status)
	}
	if !status.Running || status.Transport != "udp" {
		t.Fatalf("状态字段错误: %+v", status)
	}

	// 无人工会话时点流必须被拒绝（自动化/算法事件路径拿不到管理员会话）。
	rec = httptest.NewRecorder()
	srv.handleGB28181Play(rec, httptest.NewRequest(http.MethodPost, "/api/v1/gb28181/channels/123/play", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无人工会话点流应 401，实际 %d", rec.Code)
	}

	ctx := control.WithHumanSession(context.Background(), "user-1", model.RoleAdmin)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/gb28181/channels/123/play", nil).WithContext(ctx)
	rec = httptest.NewRecorder()
	srv.handleGB28181Play(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("管理员点流应 200，实际 %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["url"] != service.url {
		t.Fatalf("播放地址错误: %+v", body)
	}
}
