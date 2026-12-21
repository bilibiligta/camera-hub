package api

// 嵌入接口 HTTP 层测试：验证鉴权状态码、功能屏蔽、设备范围过滤，
// 以及 /api/v1/embed/** 路由不被 authRequired 全局包装误伤。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// newTestEmbedServer 构造带最小 Hub 的 Server，用于接口层测试。
func newTestEmbedServer(t *testing.T) (*Server, *EmbedTokenManager) {
	t.Helper()
	mgr, err := NewEmbedTokenManager(filepath.Join(t.TempDir(), "embed_tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	hub := &Hub{
		devices: map[string]*model.Device{
			"cam-1": {ID: "cam-1", Name: "前门", Protocol: model.ProtocolRTSP, Enabled: true, StreamReady: true, StreamURL: "http://127.0.0.1:1984/webrtc/cam-1"},
			"cam-2": {ID: "cam-2", Name: "后院", Protocol: model.ProtocolRTSP, Enabled: true, StreamReady: true, StreamURL: "http://127.0.0.1:1984/webrtc/cam-2"},
		},
		audio:  control.NewAudioController(nil, control.NewSafetyState()),
		config: &model.Config{},
	}
	srv := &Server{hub: hub, embedTokens: mgr}
	return srv, mgr
}

// embedRequest 发起一个带 Bearer 令牌与指定来源 IP 的请求。
func embedRequest(srv *Server, method, path, token, remoteIP string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remoteIP + ":12345"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

// TestEmbedAPIAuthFailures 验证令牌无效/IP 越权/功能屏蔽对应的 HTTP 状态码。
func TestEmbedAPIAuthFailures(t *testing.T) {
	srv, mgr := newTestEmbedServer(t)
	_, liveOnly := createTestToken(t, mgr,
		[]string{EmbedFeatureLive}, []string{"10.0.0.0/8"}, nil, 0)

	cases := []struct {
		label string
		path  string
		token string
		ip    string
		want  int
	}{
		{"无令牌", "/api/v1/embed/devices", "", "10.0.0.5", http.StatusUnauthorized},
		{"错误令牌", "/api/v1/embed/devices", "deadbeef", "10.0.0.5", http.StatusUnauthorized},
		{"IP 越权", "/api/v1/embed/devices", liveOnly, "192.168.1.5", http.StatusUnauthorized},
		{"合法令牌", "/api/v1/embed/devices", liveOnly, "10.0.0.5", http.StatusOK},
	}
	for _, tc := range cases {
		w := embedRequest(srv, http.MethodGet, tc.path, tc.token, tc.ip)
		if w.Code != tc.want {
			t.Errorf("%s: got %d, want %d (body=%s)", tc.label, w.Code, tc.want, w.Body.String())
		}
	}
}

// TestEmbedAPIFeatureBlocked 验证功能被屏蔽返回 403，且不能通过其他接口绕过。
func TestEmbedAPIFeatureBlocked(t *testing.T) {
	srv, mgr := newTestEmbedServer(t)
	// 只授予 live，不授予 ptz / talk / record / alarm。
	_, plain := createTestToken(t, mgr,
		[]string{EmbedFeatureLive}, []string{"127.0.0.1"}, nil, 0)

	cases := []struct {
		label string
		path  string
		want  int
	}{
		{"流地址允许", "/api/v1/embed/devices/cam-1/stream", http.StatusOK},
		{"云台被屏蔽", "/api/v1/embed/devices/cam-1/ptz", http.StatusForbidden},
		{"对讲被屏蔽", "/api/v1/embed/devices/cam-1/talk", http.StatusForbidden},
		{"录像列表被屏蔽", "/api/v1/embed/devices/cam-1/recordings", http.StatusForbidden},
		{"事件被屏蔽", "/api/v1/embed/events", http.StatusForbidden},
	}
	for _, tc := range cases {
		method := http.MethodGet
		if strings.HasSuffix(tc.path, "/ptz") || strings.HasSuffix(tc.path, "/talk") {
			method = http.MethodPost
		}
		w := embedRequest(srv, method, tc.path, plain, "127.0.0.1")
		if w.Code != tc.want {
			t.Errorf("%s: got %d, want %d (body=%s)", tc.label, w.Code, tc.want, w.Body.String())
		}
		if tc.want == http.StatusForbidden && !strings.Contains(w.Body.String(), "屏蔽") {
			t.Errorf("%s: 403 应说明功能被屏蔽, body=%s", tc.label, w.Body.String())
		}
	}
}

// TestEmbedAPIDeviceScope 验证设备范围过滤：列表只返回范围内设备，越权设备返回 403。
func TestEmbedAPIDeviceScope(t *testing.T) {
	srv, mgr := newTestEmbedServer(t)
	_, plain := createTestToken(t, mgr,
		[]string{EmbedFeatureLive, EmbedFeatureRecord}, []string{"127.0.0.1"}, []string{"cam-1"}, 0)

	w := embedRequest(srv, http.MethodGet, "/api/v1/embed/devices", plain, "127.0.0.1")
	if w.Code != http.StatusOK {
		t.Fatalf("设备列表应成功: %d %s", w.Code, w.Body.String())
	}
	var devices []model.Device
	if err := json.Unmarshal(w.Body.Bytes(), &devices); err != nil {
		t.Fatalf("解析设备列表失败: %v", err)
	}
	if len(devices) != 1 || devices[0].ID != "cam-1" {
		t.Fatalf("设备列表未按范围过滤: %+v", devices)
	}
	// 范围外设备访问流地址应被 403 拒绝。
	w = embedRequest(srv, http.MethodGet, "/api/v1/embed/devices/cam-2/stream", plain, "127.0.0.1")
	if w.Code != http.StatusForbidden {
		t.Fatalf("越权设备应返回 403: %d %s", w.Code, w.Body.String())
	}
}

// TestEmbedAPITokenAdmin 验证管理接口：仅管理员会话可签发/列表/撤销，明文只回显一次。
func TestEmbedAPITokenAdmin(t *testing.T) {
	srv, mgr := newTestEmbedServer(t)
	adminCtx := control.WithHumanSession(t.Context(), "admin-user", model.RoleAdmin)

	// 生成令牌：带管理员会话上下文直接调用处理器（authRequired 包装在路由层）。
	body := `{"name":"HA 集成","features":["live","ptz"],"ip_allowlist":["127.0.0.1"],"device_ids":["cam-1"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/embed/tokens", strings.NewReader(body)).WithContext(adminCtx)
	w := httptest.NewRecorder()
	srv.handleEmbedTokens(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("创建令牌失败: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Token == "" || created.ID == "" {
		t.Fatalf("创建响应缺少 id/token: %s", w.Body.String())
	}

	// 列表不回显 token 字段。
	req = httptest.NewRequest(http.MethodGet, "/api/v1/embed/tokens", nil).WithContext(adminCtx)
	w = httptest.NewRecorder()
	srv.handleEmbedTokens(w, req)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), created.Token) {
		t.Fatalf("列表不得回显令牌明文: %d %s", w.Code, w.Body.String())
	}

	// 无管理员会话时创建必须被拒绝。
	req = httptest.NewRequest(http.MethodPost, "/api/v1/embed/tokens", strings.NewReader(body))
	w = httptest.NewRecorder()
	srv.handleEmbedTokens(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("无会话创建应 401: %d", w.Code)
	}

	// 撤销后令牌立即失效。
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/embed/tokens/"+created.ID, nil).WithContext(adminCtx)
	w = httptest.NewRecorder()
	srv.handleEmbedTokenDelete(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("撤销失败: %d %s", w.Code, w.Body.String())
	}
	ok, _ := mgr.ValidateEmbedToken(created.Token, "127.0.0.1", EmbedFeatureLive, "cam-1")
	if ok {
		t.Fatal("撤销后令牌仍有效")
	}
}

// newTestEmbedPlaybackServer 构造带假 go2rtc 与临时录像文件的 Server。
func newTestEmbedPlaybackServer(t *testing.T) (*Server, *EmbedTokenManager) {
	t.Helper()
	srv, mgr := newTestEmbedServer(t)

	// 假 go2rtc：接受任意 POST /api/streams 注册请求。
	fakeGo2RTC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/streams" && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(fakeGo2RTC.Close)
	client, err := control.NewEgressHTTPClient(nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.hub.go2rtc = &protocol.Go2RTCClient{BaseURL: fakeGo2RTC.URL, HTTP: client}

	// 构造录像目录与文件。
	dir := t.TempDir()
	deviceDir := filepath.Join(dir, "cam-1")
	if err := os.MkdirAll(deviceDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deviceDir, "20260101_120000.mp4"), []byte("fake mp4"), 0600); err != nil {
		t.Fatal(err)
	}
	srv.hub.config.Record.Dir = dir
	return srv, mgr
}

// TestEmbedRecordingPlay 验证回放端点：返回 WebRTC URL 且带 record 功能门控。
func TestEmbedRecordingPlay(t *testing.T) {
	srv, mgr := newTestEmbedPlaybackServer(t)
	_, plain := createTestToken(t, mgr,
		[]string{EmbedFeatureRecord}, []string{"127.0.0.1"}, []string{"cam-1"}, 0)

	w := embedRequest(srv, http.MethodGet,
		"/api/v1/embed/devices/cam-1/recordings/20260101_120000.mp4/play", plain, "127.0.0.1")
	if w.Code != http.StatusOK {
		t.Fatalf("回放端点应成功: %d %s", w.Code, w.Body.String())
	}
	var payload struct {
		URL        string `json:"url"`
		Profile    string `json:"profile"`
		StreamName string `json:"stream_name"`
		Container  string `json:"container"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload.URL, "/webrtc/rec-") || payload.Profile != "record" || payload.Container != "mp4" {
		t.Fatalf("回放响应异常: %+v", payload)
	}

	// 未授予 record 功能时 403。
	_, liveOnly := createTestToken(t, mgr,
		[]string{EmbedFeatureLive}, []string{"127.0.0.1"}, []string{"cam-1"}, 0)
	w = embedRequest(srv, http.MethodGet,
		"/api/v1/embed/devices/cam-1/recordings/20260101_120000.mp4/play", liveOnly, "127.0.0.1")
	if w.Code != http.StatusForbidden {
		t.Fatalf("record 功能被屏蔽应 403: %d", w.Code)
	}
	// 设备 range 外应 403；这里 cam-2 不在范围内。
	w = embedRequest(srv, http.MethodGet,
		"/api/v1/embed/devices/cam-2/recordings/20260101_120000.mp4/play", plain, "127.0.0.1")
	if w.Code != http.StatusForbidden {
		t.Fatalf("设备越权应 403: %d", w.Code)
	}
}

// TestEmbedRecordingListIncludesPlayURL 验证列表项带相对 play_url。
func TestEmbedRecordingListIncludesPlayURL(t *testing.T) {
	srv, mgr := newTestEmbedPlaybackServer(t)
	_, plain := createTestToken(t, mgr,
		[]string{EmbedFeatureRecord}, []string{"127.0.0.1"}, []string{"cam-1"}, 0)
	w := embedRequest(srv, http.MethodGet, "/api/v1/embed/devices/cam-1/recordings", plain, "127.0.0.1")
	if w.Code != http.StatusOK {
		t.Fatalf("录像列表应成功: %d %s", w.Code, w.Body.String())
	}
	var items []map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("应有 1 条录像，实际 %d", len(items))
	}
	playURL, ok := items[0]["play_url"].(string)
	if !ok || !strings.HasSuffix(playURL, "/20260101_120000.mp4/play") {
		t.Fatalf("play_url 缺失或错误: %+v", items[0])
	}
}

// TestResolveEmbedRecordingPathTraversal 验证路径穿越防护与文件存在性校验。
func TestResolveEmbedRecordingPathTraversal(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cam-1"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cam-1", "ok.mp4"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveEmbedRecordingPath(root, "cam-1", "ok.mp4"); err != nil {
		t.Fatalf("合法路径应通过: %v", err)
	}
	for _, tc := range []struct{ device, name string }{
		{"cam-1", "../secret.mp4"},
		{"cam-1", "..\\secret.mp4"},
		{"cam-1", "sub/ok.mp4"},
		{"cam-1", "sub\\ok.mp4"},
		{"..", "ok.mp4"},
		{"cam-1", "missing.mp4"},
		{"cam-1", ""},
		{"", "ok.mp4"},
	} {
		if _, err := resolveEmbedRecordingPath(root, tc.device, tc.name); err == nil {
			t.Errorf("device=%q name=%q 应被拒绝", tc.device, tc.name)
		}
	}
}

func TestReadGrantsDoNotAllowMediaControl(t *testing.T) {
	s, m := newTestEmbedServer(t)
	_, key := createTestToken(t, m, []string{EmbedFeatureAlgo, EmbedFeatureRecord}, []string{"127.0.0.1"}, []string{"cam-1"}, 0)
	for _, route := range []string{"record_control", "analysis_control", "talk", "webrtc"} {
		method := "PUT"
		if route == "talk" || route == "webrtc" {
			method = "POST"
		}
		if got := embedRequest(s, method, "/api/v1/embed/devices/cam-1/"+route, key, "127.0.0.1"); got.Code != 403 {
			t.Fatalf("%s: %d", route, got.Code)
		}
	}
}
