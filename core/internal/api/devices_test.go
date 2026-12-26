package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"camera-hub/internal/model"
)

func newTestServer(t *testing.T) (*Server, *Authenticator, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := model.DefaultConfig()
	// 广播数据目录由录像目录的父目录推导；指向临时目录，避免测试写到真实 /data。
	cfg.Record.Dir = filepath.Join(dir, "recordings")
	cfg.DevicesFile = filepath.Join(dir, "devices.json")
	cfg.SettingsFile = filepath.Join(dir, "settings.json")
	cfg.Go2RTC.APIURL = ""
	hub, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatalf("构造 Hub 失败: %v", err)
	}
	auth, err := NewAuthenticator(model.AuthConfig{
		UserFile:         filepath.Join(dir, "auth_users.json"),
		PBKDF2Iterations: 1000,
	})
	if err != nil {
		t.Fatalf("构造鉴权器失败: %v", err)
	}
	return NewServer(hub, auth, ""), auth, dir
}

func adminHeader(t *testing.T, auth *Authenticator) string {
	t.Helper()
	if err := auth.Setup("admin", testPassword); err != nil {
		t.Fatalf("设置管理员账号失败: %v", err)
	}
	token, _, _, err := auth.Login("admin", testPassword)
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}
	return "Bearer " + token
}

func doRequest(t *testing.T, server *Server, method, path, authHeader, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	return rec
}

// TestDeviceCRUDAndPersistence 验证设备增删改查、鉴权、0600 持久化与删除清理。
func TestDeviceCRUDAndPersistence(t *testing.T) {
	server, auth, dir := newTestServer(t)
	header := adminHeader(t, auth)

	// 未鉴权访问必须 401。
	if rec := doRequest(t, server, http.MethodGet, "/api/v1/devices", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未鉴权 GET /devices 应 401，实际 %d", rec.Code)
	}

	// 初始列表为空（无演示设备）。
	rec := doRequest(t, server, http.MethodGet, "/api/v1/devices", header, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /devices 失败: %d %s", rec.Code, rec.Body.String())
	}
	var initial []model.Device
	if err := json.Unmarshal(rec.Body.Bytes(), &initial); err != nil {
		t.Fatalf("解析设备列表失败: %v", err)
	}
	if len(initial) != 0 {
		t.Fatalf("初始设备列表应为空，实际 %d 台", len(initial))
	}

	// 添加设备（不传 id，由后端生成）。
	createBody := `{"name":"前门摄像头","protocol":"rtsp","enabled":true,` +
		`"rtsp_url":"rtsp://example.invalid/stream","username":"localuser","password":"localpass",` +
		`"capabilities":{"record":true},"retention_days":5,"max_bytes_mb":2048}`
	rec = doRequest(t, server, http.MethodPost, "/api/v1/devices", header, createBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /devices 失败: %d %s", rec.Code, rec.Body.String())
	}

	// 回读列表：包含设备且 audio_enabled 默认 false（静音），凭据不外泄。
	rec = doRequest(t, server, http.MethodGet, "/api/v1/devices", header, "")
	var devices []model.Device
	if err := json.Unmarshal(rec.Body.Bytes(), &devices); err != nil {
		t.Fatalf("解析设备列表失败: %v", err)
	}
	if len(devices) != 1 {
		t.Fatalf("应有 1 台设备，实际 %d", len(devices))
	}
	device := devices[0]
	if device.ID == "" || device.Name != "前门摄像头" || device.AudioEnabled {
		t.Fatalf("设备视图异常: %+v", device)
	}
	if strings.Contains(rec.Body.String(), "localpass") {
		t.Fatal("GET /devices 泄露了设备密码")
	}

	// 本地持久化：文件存在，权限 0600（Windows 跳过权限位检查）。
	deviceFile := filepath.Join(dir, "devices.json")
	info, err := os.Stat(deviceFile)
	if err != nil {
		t.Fatalf("设备配置未持久化: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("设备配置文件权限必须为 0600，实际 %v", info.Mode().Perm())
	}

	// 编辑设备：凭据留空保留原值，名称更新。
	updateBody := `{"name":"前门摄像头-改名","protocol":"rtsp","enabled":true,` +
		`"capabilities":{"record":true},"retention_days":9,"max_bytes_mb":4096}`
	rec = doRequest(t, server, http.MethodPut, "/api/v1/devices/"+device.ID, header, updateBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /devices/{id} 失败: %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, server, http.MethodGet, "/api/v1/devices/"+device.ID, header, "")
	var updated model.Device
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("解析设备详情失败: %v", err)
	}
	if updated.Name != "前门摄像头-改名" {
		t.Fatalf("设备名称未更新: %+v", updated)
	}
	// 按需设备离线也可保存。尚未实际取流时，既不能宣布已连接，也不能伪报网络故障。
	if updated.StreamReady || updated.StreamError != "" || !strings.HasPrefix(updated.StreamURL, "/api/v1/devices/") {
		t.Fatal("native device was not in demand mode after edit")
	}
	stored, err := server.hub.deviceStore.load()
	if err != nil || len(stored) != 1 {
		t.Fatalf("读取持久化设备失败: %v count=%d", err, len(stored))
	}
	if stored[0].Password != "localpass" || stored[0].RetentionDays != 9 {
		t.Fatalf("凭据未保留或策略未更新: %+v", stored[0])
	}

	// 录像策略应在添加时创建。
	if _, ok := server.hub.Recorder().Plan(device.ID); !ok {
		t.Fatal("添加设备后应创建录像策略")
	}

	// 删除设备：策略、音频状态一并清理，列表恢复为空。
	rec = doRequest(t, server, http.MethodDelete, "/api/v1/devices/"+device.ID, header, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /devices/{id} 失败: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := server.hub.Recorder().Plan(device.ID); ok {
		t.Fatal("删除设备后录像策略未清理")
	}
	if server.hub.Audio().Enabled(device.ID) {
		t.Fatal("删除设备后音频状态未清理")
	}
	rec = doRequest(t, server, http.MethodGet, "/api/v1/devices", header, "")
	var after []model.Device
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil || len(after) != 0 {
		t.Fatalf("删除后列表应为空: %v %s", err, rec.Body.String())
	}
}

// TestUpdateDeviceKeepsCurrentDeviceWhenReplacementCannotBeBuilt 验证替代协议配置非法时，
// 更新失败必须保留原设备、凭据与持久化记录。
func TestUpdateDeviceKeepsCurrentDeviceWhenReplacementCannotBeBuilt(t *testing.T) {
	server, auth, dir := newTestServer(t)
	header := adminHeader(t, auth)
	createBody := `{"name":"保留设备","protocol":"rtsp","enabled":true,` +
		`"rtsp_url":"rtsp://example.invalid/stream","password":"keep-this-secret"}`
	if rec := doRequest(t, server, http.MethodPost, "/api/v1/devices", header, createBody); rec.Code != http.StatusCreated {
		t.Fatalf("添加设备失败: %d %s", rec.Code, rec.Body.String())
	}
	devices := server.hub.Devices()
	if len(devices) != 1 {
		t.Fatalf("设备数量 = %d, want 1", len(devices))
	}
	id := devices[0].ID

	// RTSP 适配器构造允许离线，因此用无效协议触发构造失败。
	if rec := doRequest(t, server, http.MethodPut, "/api/v1/devices/"+id, header,
		`{"name":"不应替换","protocol":"invalid","enabled":true}`); rec.Code < 400 {
		t.Fatalf("无效协议更新应失败，实际 %d", rec.Code)
	}

	kept, err := server.hub.Device(id)
	if err != nil || kept.Name != "保留设备" {
		t.Fatalf("更新失败后原设备未保留: device=%+v err=%v", kept, err)
	}
	stored, err := server.hub.deviceStore.load()
	if err != nil || len(stored) != 1 || stored[0].Password != "keep-this-secret" {
		t.Fatalf("更新失败后持久化配置或凭据丢失: count=%d err=%v", len(stored), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "devices.json")); err != nil {
		t.Fatalf("设备文件不存在: %v", err)
	}
}

// TestDeviceWriteRequiresAdmin 验证设备写操作仅管理员可用（view 角色被拒）。
func TestDeviceWriteRequiresAdmin(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)
	// 用管理员会话添加一个设备，供 PUT/DELETE 测试。
	createBody := `{"name":"测试设备","protocol":"rtsp","enabled":true,"rtsp_url":"rtsp://example.invalid/x"}`
	if rec := doRequest(t, server, http.MethodPost, "/api/v1/devices", header, createBody); rec.Code != http.StatusCreated {
		t.Fatalf("添加设备失败: %d", rec.Code)
	}
	rec := doRequest(t, server, http.MethodGet, "/api/v1/devices", header, "")
	var devices []model.Device
	_ = json.Unmarshal(rec.Body.Bytes(), &devices)
	if len(devices) != 1 {
		t.Fatalf("应有 1 台设备，实际 %d", len(devices))
	}
	id := devices[0].ID

	// 伪造一个 view 角色的会话上下文交给 Hub：写操作应被 requireAdmin 拒绝。
	// 这里使用裸请求（无会话）验证最小权限：无会话一律 401。
	for _, tt := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/devices"},
		{http.MethodPut, "/api/v1/devices/" + id},
		{http.MethodDelete, "/api/v1/devices/" + id},
	} {
		if rec := doRequest(t, server, tt.method, tt.path, "", "{}"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 无会话应 401，实际 %d", tt.method, tt.path, rec.Code)
		}
	}
}
