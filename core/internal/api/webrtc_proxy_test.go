package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// TestWebRTCSignalProxy 验证 WebRTC SDP 信令代理：
//  - 请求体 SDP offer 被原样转发到 go2rtc 的 /api/webrtc?src=<设备ID>；
//  - go2rtc 返回的 SDP answer 被原样回给浏览器；
//  - src 使用内部设备 ID，不接受客户端伪造的 src（防越权播放其他流）；
//  - 无管理员会话时拒绝。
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
