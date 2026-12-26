package media

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// 只生成本地 RTP 负载。端到端用例另用 FFmpeg 生成可解码的画面和音频。
func testFeed(t *testing.T) *Input {
	t.Helper()
	video := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{&format.H264{PayloadTyp: 96, PacketizationMode: 1}}}
	audio := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}}}
	return &Input{Medias: []*description.Media{video, audio}, Run: func(ctx context.Context, send Sink) error {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for i := uint32(1); ; i++ {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				send(video, &rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 22, SequenceNumber: uint16(i), Marker: true, Timestamp: i * 1800, PayloadType: 96}, Payload: []byte{0x65, 0x88, 0x80}})
				send(audio, &rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 33, SequenceNumber: uint16(i), Timestamp: i * 160, PayloadType: 8}, Payload: make([]byte, 160)})
			}
		}
	}}
}

func TestSharedRTSPInputAndWebRTC(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var upstream, consumers Pool
	defer upstream.Close()
	defer consumers.Close()
	server, err := upstream.Open(ctx, "cam", func(context.Context) (*Input, error) { return testFeed(t), nil })
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	open := func(ctx context.Context) (*Input, error) {
		calls.Add(1)
		return PullRTSP(ctx, server.LocalURL(), (&net.Dialer{}).DialContext)
	}
	var wg sync.WaitGroup
	var opened [6]*Stream
	for i := range opened {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := consumers.Open(ctx, "main", open)
			if err != nil {
				t.Errorf("shared input: %v", err)
				return
			}
			opened[i] = st
		}()
	}
	wg.Wait()
	if calls.Load() != 1 || opened[0] == nil {
		t.Fatalf("duplicate pulls: %d", calls.Load())
	}
	for _, st := range opened {
		if st != opened[0] {
			t.Fatal("readers did not share one stream")
		}
	}
	proxy, _ := url.Parse(opened[0].LocalURL())
	if !net.ParseIP(proxy.Hostname()).IsLoopback() || proxy.User != nil || proxy.RawQuery != "" || strings.Contains(proxy.Path, "cam") {
		t.Fatal("unsafe consumer input")
	}
	if _, err := PullRTSP(ctx, strings.TrimSuffix(proxy.String(), proxy.Path)+"/unrelated", (&net.Dialer{}).DialContext); err == nil {
		t.Fatal("unknown loopback path was accepted")
	}
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	got := make(chan webrtc.RTPCodecType, 4)
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if p, _, err := track.ReadRTP(); err == nil && len(p.Payload) > 0 {
			got <- track.Kind()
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
	gathered := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-ctx.Done():
		t.Fatal("gathering timeout")
	}
	answer, err := opened[0].Answer(ctx, []byte(pc.LocalDescription().SDP), PreviewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(answer), proxy.Path) || strings.Contains(string(answer), "rtsp:") {
		t.Fatal("input leaked into answer")
	}
	if err = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: string(answer)}); err != nil {
		t.Fatal("invalid answer")
	}
	kinds := map[webrtc.RTPCodecType]bool{}
	for len(kinds) < 2 {
		select {
		case kind := <-got:
			kinds[kind] = true
		case <-ctx.Done():
			t.Fatalf("WebRTC missing tracks, received %v", kinds)
		}
	}
	if !kinds[webrtc.RTPCodecTypeVideo] || !kinds[webrtc.RTPCodecTypeAudio] {
		t.Fatal("missing audio/video")
	}
	consumers.Close()
	select {
	case <-opened[0].Done():
	case <-time.After(2 * time.Second):
		t.Fatal("active reader leaked on removal")
	}
	if _, err = consumers.Open(ctx, "main", open); err == nil {
		t.Fatal("closed pool reopened")
	}
}

func TestPullRequiresConfiguredEgress(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := (&url.URL{Scheme: "rtsp", Host: "camera.invalid", Path: "/source", User: url.User("fixture")}).String()
	var calls atomic.Int32
	input, err := PullRTSP(ctx, source, func(context.Context, string, string) (net.Conn, error) {
		calls.Add(1)
		return nil, errors.New("private-dial-details")
	})
	if input != nil || err == nil || calls.Load() == 0 || strings.Contains(err.Error(), "fixture") || strings.Contains(err.Error(), "camera.invalid") || strings.Contains(err.Error(), "private-dial-details") {
		t.Fatal("dial policy bypassed or source information exposed")
	}
	if _, err := PullRTSP(ctx, source, nil); err == nil {
		t.Fatal("unrestricted dial accepted")
	}
}
