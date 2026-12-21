package api

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

// 真机、测试 Hub、同机中继和仅接收的 WebRTC 客户端。用内存配置，
// 不调用设备保存 API，不记录源地址、SDP 或媒体数据。
func TestLANWebRTC(t *testing.T) {
	receiver, relay := os.Getenv("CAMERA_HUB_TEST_RTC_CLIENT"), os.Getenv("CAMERA_HUB_GO2RTC_TEST_BIN")
	if os.Getenv("CAMERA_HUB_TEST_LIVE_MEDIA") != "1" || receiver == "" || relay == "" {
		t.Skip("未启用真机 WebRTC 验收")
	}
	host := os.Getenv("CAMERA_HUB_TEST_ONVIF_HOST")
	if ip := net.ParseIP(host); !ip.IsPrivate() || ip.To4() == nil {
		t.Fatal("须指定局域网 IPv4 地址")
	}
	reserve := func() net.Listener {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal("无法分配本地端口")
		}
		return l
	}
	web, rtsp := reserve(), reserve()
	webAddr, rtspAddr := web.Addr().String(), rtsp.Addr().String()
	web.Close()
	rtsp.Close()
	work := t.TempDir()
	env := []string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	opts := fmt.Sprintf(`{"app":{"modules":["api","http","ws","rtsp","exec","ffmpeg","webrtc"]},"api":{"listen":"%s"},"rtsp":{"listen":"%s"},"webrtc":{"listen":"","ice_servers":[],"filters":{"loopback":true,"ips":["127.0.0.1"],"networks":["udp4"]}},"log":{"level":"disabled","output":"none"}}`, webAddr, rtspAddr)
	cmd := exec.CommandContext(t.Context(), relay, "-c", opts)
	cmd.Env, cmd.Dir = env, work
	if cmd.Start() != nil {
		t.Fatal("本机中继启动失败")
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	cfg := model.DefaultConfig()
	cfg.DevicesFile = filepath.Join(work, "devices.json")
	cfg.SettingsFile = filepath.Join(work, "settings.json")
	cfg.Record.Dir = filepath.Join(work, "recordings")
	cfg.Go2RTC.APIURL = "http://" + webAddr
	cfg.Devices = []model.DeviceConfig{{ID: "synthetic-hub", Enabled: true, Protocol: model.ProtocolONVIF, ONVIFEndpoint: host, ONVIFLowPreview: os.Getenv("CAMERA_HUB_TEST_ONVIF_LOW_PREVIEW") == "1", ONVIFProfile: os.Getenv("CAMERA_HUB_TEST_ONVIF_PROFILE"), Username: os.Getenv("CAMERA_HUB_TEST_ONVIF_USER"), Password: os.Getenv("CAMERA_HUB_TEST_ONVIF_PASSWORD"), TranscodeH264: true, Capabilities: model.Capabilities{Audio: true}}}
	hub, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatal("构造 Hub 失败")
	}
	defer hub.Close()
	auth, err := NewAuthenticator(model.AuthConfig{UserFile: filepath.Join(work, "auth.json"), PBKDF2Iterations: 1000})
	if err != nil {
		t.Fatal("临时鉴权不可用")
	}
	token := strings.TrimPrefix(adminHeader(t, auth), "Bearer ")
	srv := httptest.NewServer(NewServer(hub, auth, "").Handler())
	defer srv.Close()
	for end := time.Now().Add(5 * time.Second); ; {
		resp, err := hub.go2rtc.HTTP.Get(cfg.Go2RTC.APIURL + "/api/streams")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(end) {
			t.Fatal("中继未就绪")
		}
		time.Sleep(50 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	rc := exec.CommandContext(ctx, receiver, strings.TrimPrefix(srv.URL, "http://127.0.0.1:"))
	rc.Env, rc.Dir, rc.Stdin = env, work, strings.NewReader(token)
	out, err := rc.CombinedOutput()
	lower := strings.ToLower(string(out))
	var signalMS int64
	var status int
	_, _ = fmt.Sscanf(lower, "signal_ms=%d status=%d", &signalMS, &status)
	t.Logf("WebRTC signal_ms=%d status=%d mediaTimeout=%t", signalMS, status, strings.Contains(lower, "media timeout"))
	v, a := strings.Contains(lower, "video/h264"), strings.Contains(lower, "audio/opus")
	t.Logf("WebRTC H264=%t Opus=%t signalFailure=%t timeout=%t", v, a, strings.Contains(lower, "signal http"), strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline"))
	if err != nil || !v || !a {
		t.Error("没有收到双轨数据")
	}
	if _, err := os.Stat(cfg.DevicesFile); !os.IsNotExist(err) {
		t.Error("测试不得保存设备文件")
	}
}
