package api

// 小米登录向导代理测试：验证三步登录态势、401 验证码透传与设备列表归一化。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

func newXiaomiTestServer(t *testing.T, handler http.HandlerFunc) *Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	hub := &Hub{
		go2rtc: &protocol.Go2RTCClient{BaseURL: srv.URL, HTTP: srv.Client()},
		safety: control.NewSafetyState(),
		config: model.DefaultConfig(),
	}
	return NewServer(hub, nil, "")
}

func TestXiaomiLoginPassthroughCaptcha(t *testing.T) {
	var received []string
	server := newXiaomiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/xiaomi" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("解析表单失败: %v", err)
		}
		if r.Form.Get("captcha") != "" {
			received = append(received, "captcha:"+r.Form.Get("captcha"))
			w.WriteHeader(http.StatusOK)
			return
		}
		received = append(received, "password:"+r.Form.Get("password"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"captcha":"aGVsbG8=","verify_phone":"138****1234"}`))
	})

	// 第一步：账号密码 → 401 验证码原样透传。
	req := httptest.NewRequest(http.MethodPost, "/api/v1/xiaomi/login",
		strings.NewReader(`{"account":"user@example.com","password":"secret"}`))
	req = req.WithContext(adminContext())
	rec := httptest.NewRecorder()
	server.handleXiaomiLogin(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("期望 401，实际 %d", rec.Code)
	}
	var challenge struct {
		Captcha     string `json:"captcha"`
		VerifyPhone string `json:"verify_phone"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &challenge); err != nil {
		t.Fatalf("解析验证码响应失败: %v", err)
	}
	if challenge.Captcha != "aGVsbG8=" || challenge.VerifyPhone != "138****1234" {
		t.Fatalf("验证码字段透传错误: %+v", challenge)
	}

	// 第二步：只带 captcha（不带账号密码）→ 200，且上游只收到 captcha。
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/xiaomi/login",
		strings.NewReader(`{"captcha":"1234"}`))
	req2 = req2.WithContext(adminContext())
	rec2 := httptest.NewRecorder()
	server.handleXiaomiLogin(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d body=%s", rec2.Code, rec2.Body.String())
	}
	if len(received) != 2 || received[0] != "password:secret" || received[1] != "captcha:1234" {
		t.Fatalf("上游收到的凭据序列错误: %v", received)
	}
}

func TestXiaomiDevicesNormalized(t *testing.T) {
	server := newXiaomiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/xiaomi" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("id") == "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`["user1"]`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sources":[{"name":"客厅摄像头","url":"xiaomi://user1:cn@192.168.1.5?did=did-1&model=model-1"}]}`))
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/xiaomi/devices?region=cn", nil)
	req = req.WithContext(adminContext())
	rec := httptest.NewRecorder()
	server.handleXiaomiDevices(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	var devices []xiaomiDeviceView
	if err := json.Unmarshal(rec.Body.Bytes(), &devices); err != nil {
		t.Fatalf("解析设备列表失败: %v", err)
	}
	if len(devices) != 1 {
		t.Fatalf("期望 1 台设备，实际 %d", len(devices))
	}
	got := devices[0]
	if got.UserID != "user1" || got.Region != "cn" || got.IP != "192.168.1.5" ||
		got.DID != "did-1" || got.Model != "model-1" || got.Name != "客厅摄像头" {
		t.Fatalf("设备字段归一化错误: %+v", got)
	}
	if got.StreamURL != "xiaomi://user1:cn@192.168.1.5?did=did-1&model=model-1" {
		t.Fatalf("stream_url 错误: %s", got.StreamURL)
	}
}
