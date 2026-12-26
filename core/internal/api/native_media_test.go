package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func apiCamera(t *testing.T) (*media.Stream, *media.Pool) {
	t.Helper()
	var pool media.Pool
	t.Cleanup(pool.Close)
	stream, err := pool.Open(t.Context(), "unit", func(context.Context) (*media.Input, error) {
		m := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{&format.H264{PayloadTyp: 96, PacketizationMode: 1}}}
		return &media.Input{Medias: []*description.Media{m}, Run: func(ctx context.Context, send media.Sink) error {
			ticker := time.NewTicker(40 * time.Millisecond)
			defer ticker.Stop()
			for i := uint32(1); ; i++ {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					send(m, &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: uint16(i), Timestamp: i * 3600, SSRC: 22, Marker: true}, Payload: []byte{0x65, 0x88, 0x80}})
				}
			}
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return stream, &pool
}

func apiOffer(t *testing.T) string {
	t.Helper()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	_, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	if err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	return offer.SDP
}

func TestNativeTranscodeAcrossProtocols(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg required")
	}
	for _, kind := range []model.Protocol{model.ProtocolRTSP, model.ProtocolONVIF, model.ProtocolGB28181, model.ProtocolXM} {
		t.Run(string(kind), func(t *testing.T) {
			hi, _ := apiCamera(t)
			lo, _ := apiCamera(t)
			s, auth, _ := newTestServer(t)
			defer s.hub.Close()
			s.hub.go2rtc = nil
			s.hub.transcode.Enabled = true
			s.hub.transcodeLimiter = protocol.NewTranscodeLimiter(1)
			s.hub.gbPlatform = &leasePlatform{source: hi.LocalURL()}
			header := adminHeader(t, auth)
			ctx := withAdmin(t.Context(), "test")
			cfg := model.DeviceConfig{ID: "view", Enabled: true, Protocol: kind, RTSPURL: hi.LocalURL(),
				SubStreamURL: lo.LocalURL(), TranscodeH264: true, GB28181Channel: "unit"}
			if kind == model.ProtocolONVIF {
				cfg.ONVIFVideo = "rtsp"
			}
			if err := s.hub.AddDevice(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			if s.hub.TranscodeUsed() != 0 || hi.Readers() != 0 || lo.Readers() != 0 {
				t.Fatal("demand device captured before use")
			}
			for _, profile := range []string{"sub", "main", "main"} {
				r := doRequest(t, s, http.MethodPost, "/api/v1/devices/view/webrtc?profile="+profile, header, apiOffer(t))
				if r.Code != 200 || !strings.Contains(r.Body.String(), "a=sendonly") || strings.Contains(r.Body.String(), "rtsp:") {
					t.Fatalf("incorrect signaling %s %d", profile, r.Code)
				}
				if profile == "sub" && (s.hub.TranscodeUsed() != 0 || hi.Readers() != 0 || lo.Readers() != 1) {
					t.Fatal("substream started main preview or used conversion")
				}
				if profile == "main" && (s.hub.TranscodeUsed() != 1 || hi.Readers() != 1) {
					t.Fatal("repeated preview failed to share upstream or conversion")
				}
			}
			if err := s.hub.DeleteDevice(ctx, cfg.ID); err != nil {
				t.Fatal(err)
			}
			if s.hub.TranscodeUsed() != 0 {
				t.Fatal("device removal leaked transcode capacity")
			}
		})
	}
}

func rejectRelay(t *testing.T, h *Hub) *atomic.Int32 {
	t.Helper()
	hits := &atomic.Int32{}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, fmt.Sprint("relay offline"), 503)
	}))
	t.Cleanup(relay.Close)
	h.go2rtc = &protocol.Go2RTCClient{BaseURL: relay.URL, HTTP: relay.Client(), MemoryOnly: true}
	return hits
}

func TestDisabledRelayDoesNotContactXiaomi(t *testing.T) {
	var calls atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(200) }))
	defer relay.Close()
	cfg := model.DefaultConfig()
	cfg.Go2RTC.Enabled = false
	cfg.Go2RTC.APIURL = relay.URL
	cfg.SettingsFile = t.TempDir() + "/settings.json"
	cfg.DevicesFile = t.TempDir() + "/devices.json"
	h, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx := withAdmin(t.Context(), "test")
	if err = h.AddDevice(ctx, model.DeviceConfig{ID: "unit", Enabled: true, Protocol: model.ProtocolXiaomi, XiaomiDeviceID: "fixture.invalid"}); err != nil {
		t.Fatal(err)
	}
	if _, err = h.RefreshStream(ctx, "unit"); err == nil || calls.Load() != 0 {
		t.Fatal("disabled relay still accessed")
	}
	if err = h.DeleteDevice(ctx, "unit"); err != nil || calls.Load() != 0 {
		t.Fatal("cleanup reached disabled service")
	}
}

func TestWebAssetsRevalidateBetweenBuilds(t *testing.T) {
	s, _, _ := newTestServer(t)
	defer s.hub.Close()
	s.staticDir = "../../../web"
	for _, path := range []string{"/", "/css/views.css", "/js/views/recording.js"} {
		r := doRequest(t, s, http.MethodGet, path, "", "")
		if r.Code != 200 || !strings.Contains(r.Header().Get("Cache-Control"), "no-cache") {
			t.Fatalf("unexpected static resource caching for %s, %d", path, r.Code)
		}
	}
}
