package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// 经过设备适配器、WebRTC 入口和中继注册路径。中继重启后应先恢复原流，
// 再恢复转码流。录像和云台仍可按原始设备 ID 查找同一个媒体源。
func TestTranscodePreviewAcrossProtocols(t *testing.T) {
	onvif := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "<trt:GetStreamUri>") {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/soap+xml")
		_, _ = io.WriteString(w, `<Envelope><Body><GetStreamUriResponse><MediaUri><Uri>rtsp://127.0.0.1/onvif</Uri></MediaUri></GetStreamUriResponse></Body></Envelope>`)
	}))
	defer onvif.Close()
	for _, cfg := range []model.DeviceConfig{
		{Protocol: model.ProtocolRTSP, RTSPURL: "rtsp://127.0.0.1/main"},
		{Protocol: model.ProtocolONVIF, ONVIFEndpoint: onvif.URL, ONVIFProfile: "profile-1"},
		{Protocol: model.ProtocolGB28181, GB28181Channel: "video"},
		{Protocol: model.ProtocolXiaomi, XiaomiDeviceID: "xiaomi://127.0.0.1?did=test"},
		{Protocol: model.ProtocolXM, RTSPURL: "rtsp://127.0.0.1/xm"},
	} {
		t.Run(string(cfg.Protocol), func(t *testing.T) {
			cfg.ID, cfg.Enabled, cfg.TranscodeH264 = "hall-"+string(cfg.Protocol), true, true
			cfg.SubStreamURL = "rtsp://127.0.0.1/alternate"
			preview := ".camera-hub-h264-" + cfg.ID
			var mu sync.Mutex
			streams := map[string]string{}
			var signaled string
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				q := r.URL.Query()
				name, src := q.Get("name"), q.Get("src")
				switch {
				case r.URL.Path == "/api/streams" && r.Method == http.MethodPatch:
					if name == preview && streams[cfg.ID] == "" {
						t.Error("preview registered before its input")
					}
					streams[name] = src
				case r.URL.Path == "/api/streams" && r.Method == http.MethodDelete:
					delete(streams, src)
				case r.URL.Path == "/api/webrtc" && r.Method == http.MethodPost && streams[src] != "":
					signaled = src
					_, _ = io.WriteString(w, "v=0\r\n")
				default:
					t.Error("unexpected relay request")
					http.NotFound(w, r)
				}
			}))
			defer relay.Close()
			s, auth, _ := newTestServer(t)
			defer s.hub.Close()
			s.hub.go2rtc = &protocol.Go2RTCClient{HTTP: relay.Client(), BaseURL: relay.URL, MemoryOnly: true}
			s.hub.gbPlatform = &leasePlatform{}
			ctx := withAdmin(t.Context(), "admin")
			header := adminHeader(t, auth)
			if err := s.hub.AddDevice(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			if s.hub.transcodeLimiter.Used() != 0 {
				t.Fatal("adding a device must not consume a preview slot")
			}
			signal := func(profile, want string) {
				t.Helper()
				mu.Lock()
				signaled = ""
				mu.Unlock()
				path := "/api/v1/devices/" + cfg.ID + "/webrtc?profile=" + profile + "&src=ignored"
				rec := doRequest(t, s, http.MethodPost, path, header, "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=recvonly\r\n")
				mu.Lock()
				defer mu.Unlock()
				if rec.Code != http.StatusOK || signaled != want {
					t.Fatalf("WebRTC %s status=%d stream=%q", profile, rec.Code, signaled)
				}
			}
			signal("sub", subStreamName(cfg.ID))
			if s.hub.transcodeLimiter.Used() != 0 {
				t.Fatal("a substream should not occupy a main preview slot")
			}
			for range 2 {
				// 模拟媒体服务只丢失内存中的注册表，Hub 和适配器保持存活。
				mu.Lock()
				clear(streams)
				mu.Unlock()
				signal("main", preview)
				mu.Lock()
				raw, converted := streams[cfg.ID], streams[preview]
				mu.Unlock()
				if raw == "" || strings.HasPrefix(raw, "ffmpeg:") || converted != "ffmpeg:"+cfg.ID+"#video=h264#audio=opus" || s.hub.transcodeLimiter.Used() != 1 {
					t.Fatal("expected one H.264/Opus preview and the unchanged camera input")
				}
			}
			if err := s.hub.DeleteDevice(ctx, cfg.ID); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(streams) != 0 || s.hub.transcodeLimiter.Used() != 0 {
				t.Fatal("device removal left a relay stream or a reserved slot")
			}
		})
	}
}
