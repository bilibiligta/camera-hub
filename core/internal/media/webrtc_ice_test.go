package media

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestICEPeerScope(t *testing.T) {
	for _, tc := range []struct {
		address      string
		lan, passive bool
	}{
		{"::1", true, true}, {"fd00::1", true, true}, {"fe80::1", true, true},
		{"100.64.0.1", true, true}, {"192.0.2.2", false, false}, {"::ffff:192.0.2.2", false, false},
		{"2001:db8::1", false, true}, {"ff02::1", false, false}, {"::", false, false},
		{"64:ff9b::1", false, false}, {"", false, false},
	} {
		ip := net.ParseIP(tc.address)
		if allowICEPeer(ip, false) != tc.lan || allowICEPeer(ip, true) != tc.passive {
			t.Errorf("unexpected candidate policy for fixture %q", tc.address)
		}
	}
}

func TestICEInvalidPortsFailClosed(t *testing.T) {
	for _, ports := range []string{"0-0", "500-1024", "9000", "9000-8999", "8556-65536", "abc-9999"} {
		t.Setenv("CAMERA_HUB_ICE_UDP_RANGE", ports)
		pc, err := localPeer(true)
		if pc != nil {
			pc.Close()
		}
		if !errors.Is(err, ErrSource) {
			t.Fatal("invalid UDP range silently allowed unrestricted ports")
		}
	}
}

func TestPassiveICEBrowserLoopback(t *testing.T) {
	t.Setenv("CAMERA_HUB_ICE_IPV6", "true")
	t.Setenv("CAMERA_HUB_ICE_UDP_RANGE", "8556-8595")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal("cannot create loopback peer")
	}
	defer pc.Close()
	got := make(chan bool, 1)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		p, _, err := tr.ReadRTP()
		got <- err == nil && len(p.Payload) > 0
	})
	_, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	if err != nil {
		t.Fatal("cannot request video")
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal("cannot create offer")
	}
	ready := webrtc.GatheringCompletePromise(pc)
	if pc.SetLocalDescription(offer) != nil {
		t.Fatal("invalid offer")
	}
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("candidate gathering timeout")
	}
	var pool Pool
	defer pool.Close()
	source, err := pool.Open(ctx, "test", func(context.Context) (*Input, error) { return testFeed(t), nil })
	if err != nil {
		t.Fatal(err)
	}
	raw := pc.LocalDescription().SDP
	lite := strings.Replace(raw, "m=video", "a=ice-lite\r\nm=video", 1)
	if _, err = source.Answer(ctx, []byte(lite), PreviewOptions{}); !errors.Is(err, ErrFormat) {
		t.Fatal("accepted remote ICE-lite")
	}
	answer, err := source.Answer(ctx, []byte(raw), PreviewOptions{})
	if err != nil {
		t.Fatal("unable to answer browser")
	}
	if !strings.Contains(string(answer), "a=ice-lite") {
		t.Fatal("server is not passive")
	}
	candidates := 0
	for _, line := range strings.Split(string(answer), "\n") {
		if !strings.HasPrefix(line, "a=candidate:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 8 || !strings.EqualFold(fields[2], "udp") {
			t.Fatal("unexpected candidate transport")
		}
		port, err := strconv.Atoi(fields[5])
		if err != nil || port < 8556 || port > 8595 {
			t.Fatal("candidate outside configured range")
		}
		candidates++
	}
	if candidates == 0 {
		t.Fatal("missing host candidate")
	}
	if pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: string(answer)}) != nil {
		t.Fatal("invalid answer")
	}
	select {
	case ok := <-got:
		if !ok {
			t.Fatal("no video payload")
		}
	case <-ctx.Done():
		t.Fatal("passive loopback video timeout")
	}
}

func TestICEPortExhaustionDoesNotEscapeRange(t *testing.T) {
	t.Setenv("CAMERA_HUB_ICE_IPV6", "true")
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("no local UDP port")
	}
	port := strconv.Itoa(c.LocalAddr().(*net.UDPAddr).Port)
	c.Close()
	t.Setenv("CAMERA_HUB_ICE_UDP_RANGE", port+"-"+port)
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal("cannot create test browser")
	}
	defer pc.Close()
	if _, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal("cannot request video")
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal("cannot create offer")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var pool Pool
	defer pool.Close()
	source, err := pool.Open(ctx, "preview", func(context.Context) (*Input, error) { return testFeed(t), nil })
	if err != nil {
		t.Fatal("cannot create local test stream")
	}
	if _, err = source.Answer(ctx, []byte(offer.SDP), PreviewOptions{}); err != nil {
		t.Fatal("first session did not acquire the single configured port")
	}
	if reply, err := source.Answer(ctx, []byte(offer.SDP), PreviewOptions{}); !errors.Is(err, ErrSource) || len(reply) != 0 {
		t.Fatal("second session should fail without an available UDP candidate")
	}
	if source.Readers() != 1 {
		t.Fatal("failed peer retained a media reader")
	}
}
