package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// TestWebRTCSignalProxy 验证 WebRTC SDP 信令代理：
//   - 请求体 SDP offer 被原样转发到 go2rtc 的 /api/webrtc?src=<设备ID>；
//   - go2rtc 返回的 SDP answer 被原样回给浏览器；
//   - src 使用内部设备 ID，不接受客户端伪造的 src（防越权播放其他流）；
//   - 无管理员会话时拒绝。
func TestWebRTCSignalProxy(t *testing.T) {
	srv, auth, _ := newTestServer(t)

	var gotSrc string
	var gotOffer string
	answerSDP := "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"
	fakeGo2RTC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/streams" && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/api/webrtc" && r.Method == http.MethodPost {
			gotSrc = r.URL.Query().Get("src")
			b, _ := io.ReadAll(r.Body)
			gotOffer = string(b)
			if ct := r.Header.Get("Content-Type"); ct != "application/sdp" {
				t.Errorf("Content-Type = %q, want application/sdp", ct)
			}
			w.Header().Set("Content-Type", "application/sdp")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(answerSDP))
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

	// 添加一台 RTSP 设备，触发流注册（假 go2rtc 返回 200）。
	adminCtx := withAdmin(context.Background(), "admin")
	cfg := model.DeviceConfig{
		ID:       "cam-proxy-test",
		Enabled:  true,
		Name:     "测试相机",
		Protocol: model.ProtocolRTSP,
		RTSPURL:  "rtsp://user:secret@10.0.0.5/stream",
	}
	if err := srv.hub.AddDevice(adminCtx, cfg); err != nil {
		t.Fatalf("添加设备失败: %v", err)
	}

	offerSDP := "v=0\r\no=- 1 1 IN IP4 192.168.1.10\r\ns=-\r\nt=0 0\r\n"

	// 先设置管理员账号（消除首启状态），否则所有鉴权接口返回 503。
	header := adminHeader(t, auth)

	// 无会话：拒绝。
	rec := doRequest(t, srv, http.MethodPost, "/api/v1/devices/cam-proxy-test/webrtc", "", offerSDP)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无会话应 401, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 带会话：放行，且伪造的 src 查询参数被忽略（src 必须为设备 ID）。
	rec = doRequest(t, srv, http.MethodPost,
		"/api/v1/devices/cam-proxy-test/webrtc?src=other-camera", header, offerSDP)
	if rec.Code != http.StatusOK {
		t.Fatalf("带会话应 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != answerSDP {
		t.Fatalf("answer 不符: got %q want %q", rec.Body.String(), answerSDP)
	}
	if gotOffer != offerSDP {
		t.Fatalf("offer 未被原样转发: got %q want %q", gotOffer, offerSDP)
	}
	if gotSrc != "cam-proxy-test" {
		t.Fatalf("src 必须为设备 ID，got %q", gotSrc)
	}
	// 确认 RTSP 源凭据没有出现在转发给 go2rtc 的 URL 或响应中。
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatal("响应中泄露了源地址凭据")
	}
}

// withAdmin 构造带管理员身份的人工会话上下文（复用项目约定）。
func withAdmin(ctx context.Context, user string) context.Context {
	return control.WithHumanSession(ctx, user, model.RoleAdmin)
}

func TestXiaomiWebRTCUsesTranscodedPreview(t *testing.T) {
	srv, auth, _ := newTestServer(t)
	var preview, signaled string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/streams":
			if r.Method == http.MethodPatch && r.URL.Query().Get("src") == "ffmpeg:xiaomi1#video=h264#audio=opus" {
				preview = r.URL.Query().Get("name")
			}
		case "/api/webrtc":
			signaled = r.URL.Query().Get("src")
			_, _ = io.WriteString(w, "v=0\r\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	srv.hub.go2rtc = &protocol.Go2RTCClient{BaseURL: upstream.URL, HTTP: upstream.Client(), MemoryOnly: true}
	defer srv.hub.Close()
	cfg := model.DeviceConfig{ID: "xiaomi1", Protocol: model.ProtocolXiaomi, Enabled: true, XiaomiDeviceID: "xiaomi://camera.invalid?did=example", TranscodeH264: true}
	if err := srv.hub.AddDevice(withAdmin(t.Context(), "admin"), cfg); err != nil {
		t.Fatal(err)
	}
	header := adminHeader(t, auth)
	endpoint := "/api/v1/devices/xiaomi1/webrtc?src=other-camera"
	offer := "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=recvonly\r\n"
	denied := doRequest(t, srv, http.MethodPost, endpoint, header, strings.ReplaceAll(offer, "recvonly", "sendonly"))
	if denied.Code != http.StatusBadRequest || signaled != "" {
		t.Fatal("preview accepted a microphone track")
	}
	rec := doRequest(t, srv, http.MethodPost, endpoint, header, offer)
	if rec.Code != http.StatusOK || preview == "" || signaled != preview || preview == cfg.ID || preview == "other-camera" {
		t.Fatal("WebRTC signaled the wrong stream")
	}
}

func TestWebRTCSignalColdStartAndCancellation(t *testing.T) {
	srv, _, _ := newTestServer(t)
	defer srv.hub.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("src") {
		case "slow":
			time.Sleep(40 * time.Millisecond)
			_, _ = io.WriteString(w, "v=0\r\n")
		case "redirect":
			http.Redirect(w, r, "/api/webrtc?src=slow", http.StatusTemporaryRedirect)
		case "oversize":
			_, _ = io.WriteString(w, strings.Repeat("A", 512*1024+1))
		}
	}))
	defer up.Close()
	client := up.Client()
	client.Timeout = 5 * time.Millisecond
	srv.hub.go2rtc = &protocol.Go2RTCClient{BaseURL: up.URL, HTTP: client}
	for _, tc := range []struct {
		name   string
		cancel bool
		status int
	}{
		{"slow", false, 200}, {"slow", true, 502}, {"redirect", false, 502}, {"oversize", false, 502}, {"empty", false, 502},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		if tc.cancel {
			cancel()
		}
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader("v=0\r\nm=video 9 RTP/AVP 96\r\na=recvonly\r\n"))
		rec := httptest.NewRecorder()
		srv.signalStream(rec, req, tc.name)
		cancel()
		if rec.Code != tc.status || client.Timeout != 5*time.Millisecond || client.CheckRedirect != nil {
			t.Errorf("%s cancel=%t: status %d or shared HTTP settings changed", tc.name, tc.cancel, rec.Code)
		}
	}
}

func TestXiaomiConfiguredQuality(t *testing.T) {
	srv, auth, _ := newTestServer(t)
	var preview, signaled, raw string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/streams":
			if r.Method == http.MethodPatch && r.URL.Query().Get("name") == "xiaomi1" {
				raw = r.URL.Query().Get("src")
			}
			if r.Method == http.MethodPatch && r.URL.Query().Get("src") == "ffmpeg:xiaomi1#video=h264#audio=opus#bitrate=4M" {
				preview = r.URL.Query().Get("name")
			}
		case "/api/webrtc":
			signaled = r.URL.Query().Get("src")
			_, _ = io.WriteString(w, "v=0\r\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	srv.hub.go2rtc = &protocol.Go2RTCClient{BaseURL: upstream.URL, HTTP: upstream.Client(), MemoryOnly: true}
	defer srv.hub.Close()
	cfg := model.DeviceConfig{ID: "xiaomi1", Protocol: model.ProtocolXiaomi, Enabled: true, XiaomiDeviceID: "xiaomi://camera.invalid?did=example", TranscodeH264: true, PreviewBitrate: "4", XiaomiSubtype: "2"}
	if err := srv.hub.AddDevice(withAdmin(t.Context(), "admin"), cfg); err != nil {
		t.Fatal(err)
	}
	header := adminHeader(t, auth)
	endpoint := "/api/v1/devices/xiaomi1/webrtc?src=other-camera"
	offer := "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=recvonly\r\n"
	denied := doRequest(t, srv, http.MethodPost, endpoint, header, strings.ReplaceAll(offer, "recvonly", "sendonly"))
	if denied.Code != http.StatusBadRequest || signaled != "" {
		t.Fatal("preview accepted a microphone track")
	}
	rec := doRequest(t, srv, http.MethodPost, endpoint, header, offer)
	if !strings.Contains(raw, "subtype=2") || rec.Code != http.StatusOK || preview == "" || signaled != preview || preview == cfg.ID || preview == "other-camera" {
		t.Fatal("WebRTC signaled the wrong stream")
	}
}

type nativePreview struct {
	protocol.Adapter
	calls int
}

func (a *nativePreview) AnswerPreview(ctx context.Context, profile string, offer []byte) ([]byte, error) {
	a.calls++
	if _, ok := ctx.Deadline(); !ok || profile != "main" || !strings.Contains(string(offer), "recvonly") {
		return nil, model.ErrUnsupported
	}
	return []byte("v=0\r\ns=independent\r\n"), nil
}

func TestIndependentPreviewWithoutRelay(t *testing.T) {
	srv, auth, _ := newTestServer(t)
	defer srv.hub.Close()
	header := adminHeader(t, auth)
	cfg := model.DeviceConfig{ID: "standalone", Enabled: true, Protocol: model.ProtocolRTSP, RTSPURL: "rtsp://test.invalid/main"}
	if err := srv.hub.AddDevice(withAdmin(t.Context(), "admin"), cfg); err != nil {
		t.Fatal(err)
	}
	a := &nativePreview{Adapter: srv.hub.lookup(cfg.ID)}
	srv.hub.adapters[cfg.ID] = a
	const path = "/api/v1/devices/standalone/webrtc"
	const offer = "v=0\r\nm=video 9 RTP/AVP 96\r\na=recvonly\r\n"
	for _, bad := range []string{"", strings.ReplaceAll(offer, "recvonly", "sendrecv"), strings.Repeat("x", maxSDP+1)} {
		if r := doRequest(t, srv, "POST", path, header, bad); r.Code != 400 {
			t.Fatalf("bad offer accepted: %d", r.Code)
		}
	}
	if r := doRequest(t, srv, "POST", path, "", offer); r.Code != 401 {
		t.Fatal("unauthenticated preview")
	}
	if r := doRequest(t, srv, "POST", path+"?profile=unknown", header, offer); r.Code == 200 {
		t.Fatal("invalid profile")
	}
	r := doRequest(t, srv, "POST", path, header, offer)
	if a.calls != 1 || r.Code != 200 || r.Header().Get("Cache-Control") != "no-store" || !strings.Contains(r.Body.String(), "independent") {
		t.Fatalf("calls %d status %d", a.calls, r.Code)
	}
}
