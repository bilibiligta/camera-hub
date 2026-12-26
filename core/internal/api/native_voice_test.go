package api

import (
	"bytes"
	"encoding/base64"
	"net"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

// Loopback speaker using the gortsplib v5.8.0 server-play-backchannel example (MIT).
type testSpeaker struct {
	stream  *gortsplib.ServerStream
	packets chan *rtp.Packet
	closed  chan struct{}
}

func (h *testSpeaker) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, h.stream, nil
}
func (h *testSpeaker) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, h.stream, nil
}
func (h *testSpeaker) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	ctx.Session.OnPacketRTPAny(func(m *description.Media, _ format.Format, p *rtp.Packet) {
		if m.IsBackChannel {
			select {
			case h.packets <- p.Clone():
			default:
			}
		}
	})
	return &base.Response{StatusCode: base.StatusOK}, nil
}
func (h *testSpeaker) OnSessionClose(*gortsplib.ServerHandlerOnSessionCloseCtx) {
	select {
	case h.closed <- struct{}{}:
	default:
	}
}

func loopbackSpeaker(t *testing.T) (*testSpeaker, string) {
	t.Helper()
	h := &testSpeaker{packets: make(chan *rtp.Packet, 100), closed: make(chan struct{}, 4)}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &gortsplib.Server{RTSPAddress: l.Addr().String(), Handler: h, Listen: func(string, string) (net.Listener, error) { return l, nil }}
	h.stream = &gortsplib.ServerStream{Server: server, Desc: &description.Session{Medias: []*description.Media{
		{Type: description.MediaTypeVideo, Formats: []format.Format{&format.H264{PayloadTyp: 96, PacketizationMode: 1}}},
		{Type: description.MediaTypeAudio, IsBackChannel: true, Formats: []format.Format{&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}}},
	}}}
	if err = server.Start(); err != nil {
		l.Close()
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	if err = h.stream.Initialize(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.stream.Close)
	return h, (&url.URL{Scheme: "rtsp", Host: l.Addr().String(), Path: "/fixture"}).String()
}

func TestNativeTalkThenBroadcast(t *testing.T) {
	// XM uses DVRIP (covered by TestXMTalk), not an RTSP backchannel.
	for _, kind := range []model.Protocol{model.ProtocolRTSP, model.ProtocolONVIF} {
		t.Run(string(kind), func(t *testing.T) {
			speaker, src := loopbackSpeaker(t)
			s, _, dir := newTestServer(t)
			defer s.hub.Close()
			hits := rejectRelay(t, s.hub)
			cfg := model.DeviceConfig{ID: "speaker", Protocol: kind, Enabled: true, RTSPURL: src, Capabilities: model.Capabilities{Talk: true}}
			if kind == model.ProtocolONVIF {
				cfg.ONVIFVideo = "rtsp"
			}
			if err := s.hub.AddDevice(withAdmin(t.Context(), "qa"), cfg); err != nil {
				t.Fatal(err)
			}
			mgr, err := NewEmbedTokenManager(filepath.Join(dir, "embed_tokens.json"))
			if err != nil {
				t.Fatal(err)
			}
			s.SetEmbedTokens(mgr)
			_, token := createTestToken(t, mgr, []string{EmbedFeatureTalk}, []string{"127.0.0.1"}, []string{cfg.ID}, 0)
			talk := func(action string, data []byte, want int) {
				t.Helper()
				body := `{"session":"0123456789abcdef0123456789abcdef","action":"` + action + `","audio":"` + base64.StdEncoding.EncodeToString(data) + `"}`
				req := httptest.NewRequest("POST", "/api/v1/embed/devices/speaker/talk", strings.NewReader(body))
				req.RemoteAddr = "127.0.0.1:12345"
				req.Header.Set("Authorization", "Bearer "+token)
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, req)
				if w.Code != want {
					t.Fatalf("%s returned HTTP %d", action, w.Code)
				}
			}
			receive := func(want []byte) {
				t.Helper()
				select {
				case p := <-speaker.packets:
					if p.PayloadType != 8 || !bytes.Equal(p.Payload, want) {
						t.Fatalf("unexpected speaker payload, %d bytes", len(p.Payload))
					}
				case <-time.After(time.Second):
					t.Fatal("speaker received no RTP")
				}
			}
			waitClosed := func() {
				t.Helper()
				select {
				case <-speaker.closed:
				case <-time.After(time.Second):
					t.Fatal("RTSP session not closed")
				}
			}
			frame := bytes.Repeat([]byte{0xaa}, 160)
			talk("start", nil, 200)
			talk("audio", frame, 204)
			receive(frame)
			talk("stop", nil, 200)
			waitClosed()
			task := newScheduledExecTask(t, s, "speaker", []string{cfg.ID}, time.Now(), nil)
			tail := bytes.Repeat([]byte{0xd5}, 160)
			s.runDueBroadcastTasks(t.Context(), execOpts(append(frame, tail...), 20*time.Millisecond), time.Now())
			if execTaskByID(t, s, task.ID).Status != "done" || hits.Load() != 0 {
				t.Fatal("native broadcast failed or contacted relay")
			}
			receive(frame)
			receive(tail)
			waitClosed()
		})
	}
}
