package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"camera-hub/internal/record"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func syntheticInput(t *testing.T) *media.Input {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires local FFmpeg")
	}
	generate := func(args ...string) []byte {
		cmd := exec.CommandContext(t.Context(), "ffmpeg", append([]string{"-nostdin", "-v", "error", "-f", "lavfi"}, args...)...)
		data, err := cmd.Output()
		if err != nil {
			t.Fatal("synthetic input failed")
		}
		return data
	}
	raw := generate("-i", "testsrc2=size=480x270:rate=10", "-frames:v", "20", "-c:v", "libx264", "-threads", "1",
		"-profile:v", "baseline", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "10", "-x264-params", "aud=1:repeat-headers=1", "-f", "h264", "pipe:1")
	pcm := generate("-i", "sine=frequency=440:sample_rate=8000:duration=1", "-ac", "1", "-c:a", "pcm_alaw", "-f", "alaw", "pipe:1")
	var nals h264.AnnexB
	if err := nals.Unmarshal(raw); err != nil || len(pcm) != 8000 {
		t.Fatal("invalid source")
	}
	var units [][][]byte
	h := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
	for _, nalu := range nals {
		switch nalu[0] & 31 {
		case 9:
			units = append(units, [][]byte{})
		case 7:
			h.SPS = nalu
		case 8:
			h.PPS = nalu
		}
		if len(units) > 0 {
			i := len(units) - 1
			units[i] = append(units[i], nalu)
		}
	}
	if len(units) != 20 {
		t.Fatal("no access unit delimiters")
	}
	g := &format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}
	video := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{h}}
	audio := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{g}}
	return &media.Input{Medias: []*description.Media{video, audio}, Run: func(ctx context.Context, send media.Sink) error {
		v, _ := h.CreateEncoder()
		v.PayloadMaxSize = 1100
		a, _ := g.CreateEncoder()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for n := 0; ; n++ {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				if n%5 == 0 {
					packets, err := v.Encode(units[n/5%len(units)])
					if err != nil {
						return err
					}
					for _, p := range packets {
						p.Timestamp += uint32(n * 1800)
						send(video, p)
					}
				}
				i := n % 50 * 160
				packets, err := a.Encode(pcm[i : i+160])
				if err != nil {
					return err
				}
				for _, p := range packets {
					p.Timestamp += uint32(n * 160)
					send(audio, p)
				}
			}
		}
	}}
}

// Exercise the same authenticated signaling as the HA card and wait for
// actual RTP on both tracks. A successful SDP exchange alone is insufficient.
func receiveEmbeddedAV(t *testing.T, s *Server, token, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	got := make(chan webrtc.RTPCodecType, 2)
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for i := 0; i < 3; i++ {
			packet, _, err := track.ReadRTP()
			if err != nil || len(packet.Payload) == 0 {
				return
			}
		}
		select {
		case got <- track.Kind():
		case <-ctx.Done():
		}
	})
	for _, kind := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio} {
		if _, err = pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			t.Fatal(err)
		}
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("ICE timeout")
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(pc.LocalDescription().SDP))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/sdp")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "rtsp:") {
		t.Fatalf("invalid embed response, HTTP %d", w.Code)
	}
	if pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: w.Body.String()}) != nil {
		t.Fatal("invalid SDP answer")
	}
	seen := map[webrtc.RTPCodecType]bool{}
	for !seen[webrtc.RTPCodecTypeVideo] || !seen[webrtc.RTPCodecTypeAudio] {
		select {
		case kind := <-got:
			seen[kind] = true
		case <-ctx.Done():
			t.Fatalf("missing media, received %v", seen)
		}
	}
}

type fixtureGBInput struct {
	leasePlatform
	feed   *media.Input
	opens  atomic.Int32
	active atomic.Int32
}

func (p *fixtureGBInput) OpenNative(context.Context, string) (*media.Input, error) {
	p.opens.Add(1)
	p.active.Add(1)
	in := *p.feed
	in.Close = func() { p.active.Add(-1) }
	return &in, nil
}

func TestEmbedLiveAcrossProtocols(t *testing.T) {
	for _, kind := range []model.Protocol{model.ProtocolRTSP, model.ProtocolONVIF, model.ProtocolXM, model.ProtocolGB28181} {
		t.Run(string(kind), func(t *testing.T) {
			feed := syntheticInput(t)
			var pool media.Pool
			defer pool.Close()
			source, err := pool.Open(t.Context(), "qa", func(context.Context) (*media.Input, error) { return feed, nil })
			if err != nil {
				t.Fatal(err)
			}
			s, _, dir := newTestServer(t)
			defer s.hub.Close()
			hits := rejectRelay(t, s.hub)
			gb := &fixtureGBInput{}
			s.hub.gbPlatform = gb
			cfg := model.DeviceConfig{ID: "fixture", Enabled: true, Protocol: kind, RTSPURL: source.LocalURL(), GB28181Channel: "unit", Capabilities: model.Capabilities{Audio: true}}
			if kind == model.ProtocolONVIF {
				cfg.ONVIFVideo = "rtsp"
			}
			if kind == model.ProtocolGB28181 {
				gb.feed = syntheticInput(t)
				cfg.RTSPURL = ""
			}
			if err = s.hub.AddDevice(withAdmin(t.Context(), "qa"), cfg); err != nil {
				t.Fatal(err)
			}
			token := fixtureEmbedAccess(t, s, dir, cfg.ID)
			receiveEmbeddedAV(t, s, token, "/api/v1/embed/devices/fixture/webrtc")
			if hits.Load() != 0 || gb.calls.Load() != 0 {
				t.Fatal("unexpected relay or GB fallback")
			}
			if kind == model.ProtocolGB28181 {
				if gb.opens.Load() != 1 || source.Readers() != 0 {
					t.Fatal("did not consume native GB input")
				}
			} else if source.Readers() != 1 {
				t.Fatal("expected a single RTSP reader")
			}
		})
	}
}

func fixtureEmbedAccess(t *testing.T, s *Server, dir, id string) string {
	t.Helper()
	mgr, err := NewEmbedTokenManager(filepath.Join(dir, "embed_tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.SetEmbedTokens(mgr)
	_, token := createTestToken(t, mgr, []string{EmbedFeatureLive, EmbedFeatureRecord}, []string{"127.0.0.1"}, []string{id}, 0)
	return token
}

func TestNativeEndToEnd(t *testing.T) {
	checkNativeArchive(t, model.ProtocolRTSP)
}

func TestNativeArchiveAcrossProtocols(t *testing.T) {
	for _, kind := range []model.Protocol{model.ProtocolONVIF, model.ProtocolXM, model.ProtocolGB28181} {
		t.Run(string(kind), func(t *testing.T) { checkNativeArchive(t, kind) })
	}
}

func checkNativeArchive(t *testing.T, kind model.Protocol) {
	feed := syntheticInput(t)
	var source media.Pool
	defer source.Close()
	input, err := source.Open(t.Context(), "fixture", func(context.Context) (*media.Input, error) { return feed, nil })
	if err != nil {
		t.Fatal(err)
	}
	unsub := input.Subscribe(func(_ *description.Media, _ *rtp.Packet) {})
	defer unsub()
	s, _, dir := newTestServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer s.hub.Close()
	defer cancel()
	hits := rejectRelay(t, s.hub)
	gb := &fixtureGBInput{}
	if kind == model.ProtocolGB28181 {
		gb.feed = syntheticInput(t)
		s.hub.gbPlatform = gb
	}
	upstreams := func() int { return input.Readers() - 1 + int(gb.active.Load()) }
	operator := withAdmin(ctx, "qa")
	for i := 0; i < 10; i++ {
		cfg := model.DeviceConfig{ID: "fixture" + strconv.Itoa(i), Name: "本地测试 " + strconv.Itoa(i+1),
			Enabled: true, Protocol: model.ProtocolRTSP, RTSPURL: input.LocalURL(), SubStreamURL: input.LocalURL(),
			Capabilities: model.Capabilities{Audio: true, Record: true}}
		if i == 0 {
			cfg.Protocol = kind
			switch kind {
			case model.ProtocolONVIF:
				cfg.ONVIFVideo = "rtsp"
			case model.ProtocolGB28181:
				cfg.GB28181Channel = "unit"
				cfg.RTSPURL, cfg.SubStreamURL = "", ""
			}
		}
		if err = s.hub.AddDevice(operator, cfg); err != nil {
			t.Fatal(err)
		}
	}
	s.hub.Start(ctx)
	if upstreams() != 0 || hits.Load() != 0 {
		t.Fatal("adding ten demand devices must not open video")
	}
	if err := s.hub.Safety().SetAutomation(operator, true); err != nil {
		t.Fatal(err)
	}
	if err := s.hub.Safety().SetRecord(operator, true); err != nil {
		t.Fatal(err)
	}
	p, _ := s.hub.Recorder().Plan("fixture0")
	p.Audio, p.TemporaryAudio = true, true
	if err = s.hub.Recorder().SavePlan(p, nil); err != nil {
		t.Fatal(err)
	}
	cfg := model.AlgorithmConfig{Enabled: true, Confidence: .02, Targets: map[string][]string{"fixture0": {"local-motion", "local-sound"}}}
	if err = s.hub.UpdateAlgorithmSettings(operator, cfg); err != nil {
		t.Fatal(err)
	}
	if err = s.hub.Recorder().Start(operator, "fixture0", record.RecordOptions{}); err != nil {
		t.Fatal(err)
	}
	check, stop := context.WithTimeout(ctx, 14*time.Second)
	defer stop()
	found := map[model.EventType]bool{}
	for !found[model.EventMotion] || !found[model.EventSound] {
		for _, ev := range s.hub.RecentEvents() {
			if ev.DeviceID != "fixture0" {
				t.Fatal("unselected device was analyzed")
			}
			found[ev.Type] = true
		}
		select {
		case <-check.Done():
			t.Fatalf("local detectors not working, received %v", found)
		case <-time.After(80 * time.Millisecond):
		}
	}
	if hits.Load() != 0 || upstreams() != 1 || gb.calls.Load() != 0 || (kind == model.ProtocolGB28181 && gb.opens.Load() != 1) {
		t.Fatalf("two detectors and recording failed to share a single pull, count=%d", upstreams())
	}
	checkCounts := func(id string, streams, readers int, ready bool) {
		t.Helper()
		d, err := s.hub.Device(id)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(d)
		var counts struct {
			Streams int `json:"media_inputs"`
			Readers int `json:"media_readers"`
		}
		if json.Unmarshal(body, &counts) != nil || counts.Streams != streams || counts.Readers != readers || d.StreamReady != ready {
			t.Fatalf("media stats disagree: %d/%d ready=%v", counts.Streams, counts.Readers, d.StreamReady)
		}
	}
	// The event thumbnail borrows one reader on this same upstream. Verify
	// it leaves without affecting the two detectors and the recording.
	deadline := time.Now().Add(6 * time.Second)
	for {
		d, err := s.hub.Device("fixture0")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(d)
		var stats struct {
			Readers int `json:"media_readers"`
		}
		if json.Unmarshal(raw, &stats) != nil || stats.Readers != 4 {
			break
		}
		if upstreams() != 1 || hits.Load() != 0 || time.Now().After(deadline) {
			t.Fatal("event capture leaked a reader or opened another upstream")
		}
		time.Sleep(25 * time.Millisecond)
	}
	checkCounts("fixture0", 1, 3, true)
	checkCounts("fixture1", 0, 0, false)
	if err := s.hub.Recorder().Stop(operator, "fixture0"); err != nil {
		t.Fatal(err)
	}
	list, err := record.ListRecordings(s.hub.RecordDir())
	if err != nil || len(list) == 0 {
		t.Fatal("missing archive")
	}
	file := filepath.Join(s.hub.RecordDir(), list[0].DeviceID, list[0].Name)
	decoded, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", file, "-map", "0:a:0", "-f", "s16le", "pipe:1").Output()
	if err != nil || len(decoded) < 1600 || bytes.Equal(decoded, make([]byte, len(decoded))) {
		t.Fatal("recording lost audio")
	}
	if err = s.hub.UpdateAlgorithmSettings(operator, model.AlgorithmConfig{Targets: map[string][]string{}}); err != nil {
		t.Fatal(err)
	}
	token := fixtureEmbedAccess(t, s, dir, "fixture0")
	receiveEmbeddedAV(t, s, token, "/api/v1/embed/devices/fixture0/recordings/"+list[0].Name+"/webrtc")
	if hits.Load() != 0 {
		t.Fatal("recording playback contacted relay")
	}
	if os.Getenv("CAMERA_HUB_TEST_IDLE_MEDIA") == "1" {
		until := time.Now().Add(22 * time.Second)
		for upstreams() > 0 && time.Now().Before(until) {
			time.Sleep(100 * time.Millisecond)
		}
		if upstreams() != 0 {
			t.Fatal("active upstream retained after all tasks stopped")
		}
		checkCounts("fixture0", 0, 0, false)
	}
	t.Logf("10 demand devices, 1 active upstream, 2 native local detectors, %d decoded audio bytes, 0 relay requests", len(decoded))
	if kind != model.ProtocolRTSP || os.Getenv("CAMERA_HUB_QA_UI") != "1" {
		return
	}
	// Explicit local UI fixture only: actual API, login, native media, disposable configuration.
	s.staticDir = filepath.Join("..", "..", "..", "web")
	httpServer := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() { _ = httpServer.Serve(l) }()
	defer httpServer.Close()
	t.Logf("UI fixture ready on localhost port %d", l.Addr().(*net.TCPAddr).Port)
	stopFile := filepath.Join("..", "..", "..", ".tools", "stop-ui-qa")
	timeout := time.NewTimer(30 * time.Minute)
	defer timeout.Stop()
	for {
		if _, err := os.Stat(stopFile); err == nil {
			return
		}
		select {
		case <-timeout.C:
			return
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
