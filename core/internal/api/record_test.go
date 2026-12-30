package api

import (
	"camera-hub/internal/model"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordingMedia(t *testing.T) {
	server, auth, dir := newTestServer(t)
	defer server.hub.Close()
	header := adminHeader(t, auth)
	sub := filepath.Join(dir, "archive", "cam-1")
	server.hub.Recorder().SetDir(filepath.Dir(sub))
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	name := "20261201_120000.mp4"
	for _, n := range []string{name, "other.mp4", "settings.json"} {
		if err := os.WriteFile(filepath.Join(sub, n), []byte("0123456789"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	url := "/api/v1/recordings/cam-1/" + name
	for _, tc := range []struct {
		method, path, auth string
		status             int
	}{
		{"POST", url + "/webrtc", "", 401},
		{"POST", url + "/webrtc", header, 400},
		{"DELETE", url + "/webrtc", header, 405},
		{"POST", "/api/v1/recordings/cam-1/other.mp4/webrtc", header, 404},
	} {
		if got := doRequest(t, server, tc.method, tc.path, tc.auth, "").Code; got != tc.status {
			t.Fatalf("replay %s: got %d, want %d", tc.method, got, tc.status)
		}
	}
	if w := doRequest(t, server, "GET", url, "", ""); w.Code != 401 {
		t.Errorf("未认证读取返回 %d", w.Code)
	}
	if w := doRequest(t, server, "DELETE", url, "", ""); w.Code != 401 {
		t.Errorf("未认证删除返回 %d", w.Code)
	}
	req := httptest.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", header)
	req.Header.Set("Range", "bytes=3-6")
	w := httptest.NewRecorder()
	server.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusPartialContent || w.Body.String() != "3456" || w.Header().Get("Content-Range") != "bytes 3-6/10" || w.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("部分回放异常 %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if w := doRequest(t, server, "HEAD", url+"?download=1", header, ""); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") || w.Body.Len() != 0 {
		t.Error("下载响应头无效")
	}
	download := doRequest(t, server, "GET", url+"?download=1", header, "")
	if download.Code != http.StatusOK || download.Body.String() != "0123456789" ||
		!strings.HasPrefix(download.Header().Get("Content-Disposition"), "attachment") ||
		download.Header().Get("Content-Type") != "video/mp4" || !strings.Contains(download.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("下载响应内容、附件类型或缓存设置错误")
	}
	if w := doRequest(t, server, "GET", "/api/v1/recordings", header, ""); w.Code != 200 || !strings.Contains(w.Body.String(), name) || strings.Contains(w.Body.String(), "other.mp4") {
		t.Fatal("列表含非录像文件")
	}
	for _, n := range []string{"other.mp4", "settings.json", "sub/" + name, "..%5C" + name} {
		for _, method := range []string{"GET", "DELETE"} {
			if w := doRequest(t, server, method, "/api/v1/recordings/cam-1/"+n, header, ""); w.Code != 404 {
				t.Errorf("%s %s 应被拒绝，返回 %d", method, n, w.Code)
			}
		}
	}
	if w := doRequest(t, server, "DELETE", url, header, ""); w.Code != 200 {
		t.Errorf("删除录像失败 %d", w.Code)
	}
	if w := doRequest(t, server, "GET", url, header, ""); w.Code != 404 {
		t.Errorf("删除录像后仍可读取 %d", w.Code)
	}
}

func TestRecordingBrowserReplay(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires FFmpeg")
	}
	server, auth, dir := newTestServer(t)
	defer server.hub.Close()
	hits := rejectRelay(t, server.hub)
	server.hub.Recorder().SetDir(dir)
	server.hub.Start(t.Context())
	if err := os.MkdirAll(filepath.Join(dir, "test"), 0700); err != nil {
		t.Fatal(err)
	}
	token := strings.TrimPrefix(adminHeader(t, auth), "Bearer ")
	for _, tc := range []struct{ name, codec, profile string }{
		{"20261201_120000.mp4", "libx264", "baseline"},
		{"20261201_120100.mp4", "libx265", "main"},
	} {
		t.Run(tc.codec, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-nostdin",
				"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=10", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=16000",
				"-t", "4", "-c:v", tc.codec, "-profile:v", tc.profile, "-threads", "1", "-g", "10", "-c:a", "aac",
				"-movflags", "+frag_keyframe+empty_moov+default_base_moof", filepath.Join(dir, "test", tc.name))
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			path := "/api/v1/recordings/test/" + tc.name + "/webrtc"
			receiveEmbeddedAV(t, server, token, path)
			receiveEmbeddedAV(t, server, token, path+"?offset_ms=1250")
			for _, q := range []string{"-1", "0.5", "86400001", "100&offset_ms=200", ""} {
				if result := doRequest(t, server, "POST", path+"?offset_ms="+q, "Bearer "+token, ""); result.Code != 400 {
					t.Fatalf("invalid seek status %d", result.Code)
				}
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatal("replay contacted relay")
	}
}

func TestRecordingSettings(t *testing.T) {
	server, auth, dir := newTestServer(t)
	defer server.hub.Close()
	header := adminHeader(t, auth)
	server.hub.Recorder().SetDir(filepath.Join(dir, "archive"))
	body := `{"id":"cam-1","name":"camera","protocol":"rtsp","enabled":true,"rtsp_url":"rtsp://example.invalid/live","capabilities":{"record":true}}`
	if w := doRequest(t, server, "POST", "/api/v1/devices", header, body); w.Code != 201 {
		t.Fatalf("创建设备失败 %s", w.Body.String())
	}
	if w := doRequest(t, server, "POST", "/api/v1/record/cam-1", header, `{"duration_ms":-1}`); w.Code != 400 {
		t.Errorf("负时长返回 %d", w.Code)
	}
	if w := doRequest(t, server, "POST", "/api/v1/record/cam-1", header, `{}`); w.Code != 403 {
		t.Errorf("冷启动应禁止录像 %d", w.Code)
	}
	path := "/api/v1/record/plans/cam-1"
	bad := `{"schedule":{"enabled":true,"days":[1,7],"start":"18:00","end":"05:00"}}`
	if w := doRequest(t, server, "PUT", path, header, bad); w.Code != 400 {
		t.Fatalf("非法时段应被拒绝 %d", w.Code)
	}
	good := `{"enabled":true,"event_recording":false,"max_bytes":4194304,"retention_days":12,"schedule":{"enabled":true,"days":[1,2],"start":"18:00","end":"05:00"}}`
	if w := doRequest(t, server, "PUT", path, header, good); w.Code != 200 {
		t.Fatalf("保存时段失败 %d %s", w.Code, w.Body.String())
	}
	var view recordPolicyView
	w := doRequest(t, server, "GET", path, header, "")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.EventRecording || view.Schedule.Start != "18:00" || view.MaxBytes != 4194304 || view.Status.Active {
		t.Fatalf("读取时段失败 %s", w.Body.String())
	}
	cfg := model.DefaultConfig()
	cfg.DevicesFile = filepath.Join(dir, "devices.json")
	cfg.SettingsFile = filepath.Join(dir, "settings.json")
	hub, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if plan, ok := hub.Recorder().Plan("cam-1"); !ok || !plan.DisableEvents {
		t.Fatal("event preference lost after reload")
	}
	if !hub.Recorder().Schedule("cam-1").Enabled || hub.Safety().RecordEnabled() {
		t.Fatal("时段应在重启后保留，总开关保持关闭")
	}
}

func TestDeviceArchiveAccess(t *testing.T) {
	server, auth, _ := newTestServer(t)
	defer server.hub.Close()
	header := adminHeader(t, auth)
	body := `{"id":"cam-1","name":"camera","protocol":"rtsp","enabled":true,"rtsp_url":"rtsp://example.invalid/live","capabilities":{"record":true}}`
	if w := doRequest(t, server, "POST", "/api/v1/devices", header, body); w.Code != 201 {
		t.Fatalf("创建设备失败 %s", w.Body.String())
	}
	for _, tc := range []struct {
		method, id, auth string
		status           int
	}{
		{"GET", "cam-1", "", 401}, {"POST", "cam-1", header, 405}, {"GET", "missing", header, 404}, {"GET", "cam-1", header, 400},
	} {
		w := doRequest(t, server, tc.method, "/api/v1/devices/"+tc.id+"/archive", tc.auth, "")
		if w.Code != tc.status {
			t.Errorf("%s %s: %d", tc.method, tc.id, w.Code)
		}
	}
}
