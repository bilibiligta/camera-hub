package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func testXiaomiResponse(t *testing.T, handler http.HandlerFunc, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	r := httptest.NewRequest(method, "/api/v1/xiaomi/"+path, strings.NewReader(body))
	w := httptest.NewRecorder()
	handler(w, r.WithContext(adminContext()))
	if w.Code != status {
		t.Fatalf("状态码为 %d，期望 %d", w.Code, status)
	}
	if w.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatal("敏感响应必须为不可缓存的 JSON")
	}
	if !json.Valid(w.Body.Bytes()) || strings.Contains(w.Body.String(), "hidden-test") {
		t.Fatal("响应包含额外的上游信息或格式错误")
	}
	return w
}

func TestXiaomiChallengeAllowlist(t *testing.T) {
	for _, tc := range []struct {
		body string
		want string
	}{
		{`{"captcha":"aGVsbG8=","serviceToken":"hidden-test","error":"hidden-test"}`, `{"captcha":"aGVsbG8="}`},
		{`{"verify_phone":"138****1234","verify_email":"a***b@example.invalid","password":"hidden-test"}`, `{"verify_phone":"138****1234","verify_email":"a***b@example.invalid"}`},
		{`{"verify_phone":"123456789","verify_email":"hidden-test@example.invalid"}`, `{"verify":true}`},
		{`{"verify":true,"extra":{"access_token":"hidden-test"}}`, `{"verify":true}`},
	} {
		server := newXiaomiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(tc.body))
		})
		w := testXiaomiResponse(t, server.handleXiaomiLogin, "login", `{"account":"demo","password":"placeholder"}`, http.StatusUnauthorized)
		if strings.TrimSpace(w.Body.String()) != tc.want {
			t.Fatal("向导需要的验证字段不符合预期")
		}
	}
}

func TestXiaomiRejectsUnknownLoginResponses(t *testing.T) {
	for _, body := range []string{
		"hidden-test", `{"error":"hidden-test"}`, `{"captcha":"not a base64 image!","extra":"hidden-test"}`,
		`{"verify":{"token":"hidden-test"}}`, `{"verify":true}` + strings.Repeat(" ", 1<<20),
	} {
		server := newXiaomiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(body))
		})
		testXiaomiResponse(t, server.handleXiaomiLogin, "login", `{"username":"demo","password":"placeholder"}`, http.StatusBadGateway)
	}
}

func TestXiaomiVerifyAndSuccessAllowlist(t *testing.T) {
	server := newXiaomiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || len(r.PostForm) != 1 || r.PostForm.Get("verify") != "synthetic" {
			t.Error("二次验证应只提交独立验证码")
		}
		_, _ = w.Write([]byte(`{"serviceToken":"hidden-test"}`))
	})
	w := testXiaomiResponse(t, server.handleXiaomiLogin, "login", `{"account":"demo","password":"placeholder","verify":"synthetic","region":"sg"}`, http.StatusOK)
	if strings.TrimSpace(w.Body.String()) != `{"region":"sg","status":"ok"}` {
		t.Fatal("登录成功响应必须只含地区和状态")
	}
}

func TestXiaomiDoesNotForwardRedirects(t *testing.T) {
	var redirected atomic.Bool
	server := newXiaomiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/xiaomi" {
			redirected.Store(true)
			return
		}
		http.Redirect(w, r, "/unexpected?hidden-test", http.StatusTemporaryRedirect)
	})
	testXiaomiResponse(t, server.handleXiaomiLogin, "login", `{"account":"demo","password":"placeholder"}`, http.StatusBadGateway)
	testXiaomiResponse(t, server.handleXiaomiAccounts, "accounts", "", http.StatusBadGateway)
	if redirected.Load() {
		t.Fatal("登录表单或账号查询跟随了重定向")
	}
}

type xiaomiFailingTransport struct{ calls atomic.Int32 }

func (transport *xiaomiFailingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	transport.calls.Add(1)
	return nil, errors.New("hidden-test")
}

func TestXiaomiTransportErrorsStayPrivate(t *testing.T) {
	server := newXiaomiTestServer(t, func(http.ResponseWriter, *http.Request) { t.Error("意外发出网络请求") })
	transport := &xiaomiFailingTransport{}
	server.hub.go2rtc.HTTP.Transport = transport
	testXiaomiResponse(t, server.handleXiaomiLogin, "login", `{"account":"demo","password":"placeholder"}`, http.StatusBadGateway)
	testXiaomiResponse(t, server.handleXiaomiDevices, "devices", "", http.StatusBadGateway)
	for _, base := range []string{"http://user:hidden-test@127.0.0.1", "https://example.invalid", "http://127.0.0.1/?hidden-test"} {
		server.hub.go2rtc.BaseURL = base
		testXiaomiResponse(t, server.handleXiaomiAccounts, "accounts", "", http.StatusBadGateway)
	}
	if transport.calls.Load() != 2 {
		t.Fatal("上游地址检查未在传输前生效")
	}
}

func TestXiaomiAccountResponseAllowlist(t *testing.T) {
	for _, body := range []string{`{"serviceToken":"hidden-test"}`, `[{"id":"1","token":"hidden-test"}]`, `["hidden-test@example.invalid"]`, "null"} {
		server := newXiaomiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		})
		testXiaomiResponse(t, server.handleXiaomiAccounts, "accounts", "", http.StatusBadGateway)
		testXiaomiResponse(t, server.handleXiaomiDevices, "devices", "", http.StatusBadGateway)
	}
	server := newXiaomiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("id") {
			http.Error(w, "hidden-test", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`["1234"]`))
	})
	if w := testXiaomiResponse(t, server.handleXiaomiAccounts, "accounts", "", http.StatusOK); strings.TrimSpace(w.Body.String()) != `["1234"]` {
		t.Fatal("没有保留账号 ID 列表")
	}
	if w := testXiaomiResponse(t, server.handleXiaomiDevices, "devices", "", http.StatusOK); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatal("上游 404 应转换为空设备列表")
	}
}

func TestXiaomiDeviceURLsAreRebuilt(t *testing.T) {
	for _, region := range []string{"", "cn", "sg", "i2"} {
		base := "xiaomi://1234:" + region + "@192.168.10.42?did=demo-1&model=sample.camera.demo"
		server := newXiaomiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("id") == "" {
				_, _ = w.Write([]byte(`["1234"]`))
				return
			}
			if r.URL.Query().Get("region") != region {
				t.Error("设备发现丢失地区参数")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sources": []map[string]string{
				{"name": "测试设备", "url": base + "&password=hidden-test&client_private=hidden-test#hidden-test", "info": "hidden-test"},
				{"name": "hidden-test", "url": base + "&did=hidden-test"},
				{"name": "hidden-test", "url": "xiaomi://1234:hidden-test@192.168.10.42?did=demo&model=sample"},
				{"name": "hidden-test", "url": "rtsp://1234:hidden-test@192.168.10.42"},
				{"name": "hidden-test", "url": strings.Replace(base, "1234:", "other:", 1)},
				{"name": "hidden-test", "url": strings.Replace(base, "192.168.10.42", "example.invalid", 1)},
			}})
		})
		w := testXiaomiResponse(t, server.handleXiaomiDevices, "devices?region="+region, "", http.StatusOK)
		var devices []xiaomiDeviceView
		if json.Unmarshal(w.Body.Bytes(), &devices) != nil || len(devices) != 1 || devices[0].StreamURL != base || devices[0].Name != "测试设备" {
			t.Fatal("设备列表缺少必要信息或仍含有多余字段")
		}
	}
}

func TestXiaomiInvalidRegionRejectedBeforeUpstream(t *testing.T) {
	server := newXiaomiTestServer(t, func(http.ResponseWriter, *http.Request) { t.Error("无效地区不应转发") })
	testXiaomiResponse(t, server.handleXiaomiDevices, "devices?region=hidden-test", "", http.StatusBadRequest)
	testXiaomiResponse(t, server.handleXiaomiLogin, "login", `{"account":"demo","password":"placeholder","region":"hidden-test"}`, http.StatusBadRequest)
}
