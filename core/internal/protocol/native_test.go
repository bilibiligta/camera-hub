package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestNonXiaomiMediaNeverContactsRelay(t *testing.T) {
	var hits atomic.Int32
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(503) }))
	defer blocked.Close()
	client := loopbackClient(t)
	relay := &Go2RTCClient{HTTP: client, BaseURL: blocked.URL, MemoryOnly: true}
	feed := nativeTestCamera(t)
	offer := nativeVideoOffer(t)
	source, _ := url.Parse(feed.LocalURL())
	source.User = url.User("fixture")
	for _, p := range []model.Protocol{model.ProtocolRTSP, model.ProtocolONVIF, model.ProtocolXM, model.ProtocolGB28181} {
		for _, path := range []string{"factory", "direct"} {
			t.Run(string(p)+"/"+path, func(t *testing.T) {
				cfg := model.DeviceConfig{ID: "test", Protocol: p, Enabled: true, RTSPURL: source.String(), SubStreamURL: source.String(), GB28181Channel: "unit"}
				if p == model.ProtocolONVIF {
					cfg.ONVIFVideo = "rtsp"
				}
				var a Adapter
				if path == "direct" {
					a = directAdapter(cfg, client, relay)
				} else {
					var err error
					a, err = NewAdapter(cfg, client, relay, model.TranscodeConfig{}, nil)
					if err != nil {
						t.Fatal(err)
					}
				}
				defer a.(Closer).Close()
				if p == model.ProtocolGB28181 {
					gb := a.(*GB28181Adapter)
					gb.SetPlatform(testPlatform{source: source.String()})
				}
				view, err := a.StreamURL(t.Context())
				if err != nil || !strings.HasPrefix(view, "/api/v1/devices/test/webrtc") || strings.Contains(view, "fixture") {
					t.Fatal("expected local, credential-free signaling route")
				}
				signaler, ok := a.(PreviewSignaler)
				if !ok {
					t.Fatal("no native WebRTC endpoint")
				}
				local, ok := a.(NativeProvider)
				if !ok {
					t.Fatal("local recording and analysis input missing")
				}
				for _, profile := range []string{"main", "sub"} {
					src, err := local.MediaInput(t.Context(), profile)
					if err != nil {
						t.Fatal("cannot acquire native input", err)
					}
					v, err := url.Parse(src)
					if err != nil || v.User != nil || v.RawQuery != "" || v.Path == source.Path || !net.ParseIP(v.Hostname()).IsLoopback() {
						t.Fatal("unprotected media input")
					}
					if another, err := local.MediaInput(t.Context(), profile); err != nil || another != src {
						t.Fatal("incoming pull was not reused")
					}
					if profile == "main" && p == model.ProtocolGB28181 {
						for _, audio := range []bool{false, true} {
							if rec, err := a.(RecordingSourceProvider).RecordingSource(t.Context(), audio); err != nil || rec != src {
								t.Fatal("recording did not reuse native GB input")
							}
						}
					}
					answer, err := signaler.AnswerPreview(t.Context(), profile, offer)
					if err != nil || len(answer) == 0 || bytes.Contains(answer, []byte(source.Path)) || bytes.Contains(answer, []byte(source.User.String())) {
						t.Fatal("expected native preview with no source details")
					}
					assertNativePackets(t, src)
				}
				if _, err := local.MediaInput(t.Context(), "unknown"); !errors.Is(err, model.ErrUnsupported) {
					t.Fatal("invalid profile accepted")
				}
			})
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("unexpected go2rtc calls: %d", hits.Load())
	}
}

func nativeTestCamera(t *testing.T) *media.Stream {
	t.Helper()
	var server media.Pool
	t.Cleanup(server.Close)
	feed, err := server.Open(t.Context(), "input", func(context.Context) (*media.Input, error) {
		tr := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{&format.H264{PayloadTyp: 96, PacketizationMode: 1}}}
		audio := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}}}
		return &media.Input{Medias: []*description.Media{tr, audio}, Run: func(ctx context.Context, send media.Sink) error {
			samples := bytes.Repeat([]byte{0xd5}, 160)
			timer := time.NewTicker(20 * time.Millisecond)
			defer timer.Stop()
			for i := uint32(0); ; i++ {
				select {
				case <-ctx.Done():
					return nil
				case <-timer.C:
					send(tr, &rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, SSRC: 70, SequenceNumber: uint16(i), Timestamp: i * 1800, PayloadType: 96}, Payload: []byte{0x65, 0x88, 0x80}})
					send(audio, &rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 71, SequenceNumber: uint16(i), Timestamp: i * 160, PayloadType: 8}, Payload: samples})
				}
			}
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return feed
}

// 从本机入口读回原始包，避免只验证返回的地址。
func assertNativePackets(t *testing.T, src string) {
	t.Helper()
	client := loopbackClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	reader, u, err := media.RTSPClient(src, client.Transport.(*http.Transport).DialContext, false)
	if err != nil {
		t.Fatal("native reader creation failed")
	}
	defer reader.Close()
	desc, _, err := reader.Describe(u)
	if err != nil {
		t.Fatalf("local DESCRIBE failed (%T)", err)
	}
	if err := reader.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatalf("local SETUP failed (%T)", err)
	}
	samples := bytes.Repeat([]byte{0xd5}, 160)
	tracks := make(chan description.MediaType, 4)
	reader.OnPacketRTPAny(func(m *description.Media, _ format.Format, packet *rtp.Packet) {
		if (m.Type == description.MediaTypeVideo && bytes.Equal(packet.Payload, []byte{0x65, 0x88, 0x80})) ||
			(m.Type == description.MediaTypeAudio && packet.PayloadType == 8 && bytes.Equal(packet.Payload, samples)) {
			select {
			case tracks <- m.Type:
			default:
			}
		}
	})
	if _, err := reader.Play(nil); err != nil {
		t.Fatalf("local PLAY failed (%T)", err)
	}
	seen := map[description.MediaType]bool{}
	for len(seen) < 2 {
		select {
		case kind := <-tracks:
			seen[kind] = true
		case <-ctx.Done():
			t.Fatal("missing native H.264 or G.711 packets")
		}
	}
}

type testPlatform struct {
	GBPlatform
	source string
}

func (p testPlatform) SourceURL(context.Context, string) (string, error) { return p.source, nil }

// 测试只允许回环 IP，避免真实 DNS、代理和设备连接。
func loopbackClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(target)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return nil, model.ErrUnsupported
		}
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}}}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func directAdapter(cfg model.DeviceConfig, client *http.Client, legacy *Go2RTCClient) Adapter {
	switch cfg.Protocol {
	case model.ProtocolRTSP:
		return NewRTSPAdapter(cfg, legacy)
	case model.ProtocolONVIF:
		return NewONVIFAdapter(cfg, client, legacy)
	case model.ProtocolGB28181:
		return NewGB28181Adapter(cfg, client, legacy)
	case model.ProtocolXM:
		return NewXMAdapter(cfg, client, legacy)
	default:
		panic("unexpected test protocol")
	}
}

func TestDirectMissingEgress(t *testing.T) {
	for _, p := range []model.Protocol{model.ProtocolRTSP, model.ProtocolONVIF, model.ProtocolXM, model.ProtocolGB28181} {
		t.Run(string(p), func(t *testing.T) {
			for _, client := range []*http.Client{nil, {}, {Transport: (*http.Transport)(nil)}, {Transport: &http.Transport{}}, {Transport: http.DefaultTransport}} {
				cfg := model.DeviceConfig{ID: "direct", Protocol: p, GB28181Channel: "sample"}
				cfg.RTSPURL = (&url.URL{Scheme: "rtsp", Host: net.IPv4(127, 0, 0, 1).String(), Path: "/test"}).String()
				if p == model.ProtocolONVIF {
					cfg.ONVIFVideo = "rtsp"
				}
				if p == model.ProtocolGB28181 {
					cfg.MediaServerURL = (&url.URL{Scheme: "http", Host: net.IPv4(127, 0, 0, 1).String()}).String()
				}
				var legacy *Go2RTCClient
				if client != nil {
					legacy = &Go2RTCClient{HTTP: client}
				}
				a := directAdapter(cfg, client, legacy)
				if route, err := a.StreamURL(t.Context()); err != nil || !strings.HasPrefix(route, "/api/") {
					t.Fatal("missing platform route")
				}
				if input, err := a.(NativeProvider).MediaInput(t.Context(), "main"); err == nil || input != "" {
					t.Fatal("media opened without egress")
				}
				if err := a.Talk(t.Context(), true); err == nil {
					t.Fatal("talk opened without egress")
				}
				if err := a.(TalkAudioWriter).WriteTalkAudio(t.Context(), []byte{1}); err == nil {
					t.Fatal("wrote to inactive talk")
				}
				if onvif, ok := a.(*ONVIFAdapter); ok {
					if _, err := onvif.AnswerArchive(t.Context(), 1, nil); err == nil {
						t.Fatal("archive opened without egress")
					}
				}
				for range 2 {
					if err := a.(Closer).Close(); err != nil {
						t.Fatal("close failed")
					}
				}
			}
		})
	}
}

func nativeVideoOffer(t *testing.T) []byte {
	t.Helper()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal("create local peer")
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal("create receiving video track")
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal("create receive-only offer")
	}
	return []byte(offer.SDP)
}

func TestDirectEgressDenial(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("egress rejection triggered a relay request")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer relay.Close()
	source := nativeTestCamera(t)
	src, _ := url.Parse(source.LocalURL())
	for _, p := range []model.Protocol{model.ProtocolRTSP, model.ProtocolONVIF, model.ProtocolXM, model.ProtocolGB28181} {
		t.Run(string(p), func(t *testing.T) {
			var attempts atomic.Int32
			deny := func(_ context.Context, _, target string) (net.Conn, error) {
				if target != src.Host {
					t.Error("unexpected outbound target")
				}
				attempts.Add(1)
				return nil, errors.New(t.Name())
			}
			client := &http.Client{Transport: &http.Transport{DialContext: deny}}
			legacy := &Go2RTCClient{HTTP: relay.Client(), BaseURL: relay.URL}
			if p == model.ProtocolRTSP {
				legacy.HTTP = client
			}
			cfg := model.DeviceConfig{ID: "denied", Protocol: p, RTSPURL: src.String(), SubStreamURL: src.String(), XMEndpoint: src.Host, Username: t.Name()}
			if p == model.ProtocolONVIF {
				cfg.ONVIFVideo = "rtsp"
			}
			a := directAdapter(cfg, client, legacy)
			defer a.(Closer).Close()
			if gb, ok := a.(*GB28181Adapter); ok {
				gb.SetPlatform(testPlatform{source: src.String()})
			}
			check := func(err error) {
				t.Helper()
				if err == nil || strings.Contains(err.Error(), t.Name()) || attempts.Swap(0) != 1 {
					t.Fatal("expected one denied dial with a sanitized error")
				}
			}
			for _, profile := range []string{"main", "sub"} {
				_, err := a.(NativeProvider).MediaInput(t.Context(), profile)
				check(err)
			}
			if p != model.ProtocolGB28181 {
				check(a.Talk(t.Context(), true))
			}
			if p == model.ProtocolONVIF || p == model.ProtocolRTSP {
				cfg.Username = ""
				cfg.TalkProtocol = model.TalkProtocolMultitrans
				voice := directAdapter(cfg, client, legacy)
				defer voice.(Closer).Close()
				check(voice.Talk(t.Context(), true))
			}
			if source.Readers() != 0 {
				t.Fatal("a denied request reached the source")
			}
		})
	}
}

func TestDirectGBExternalEgress(t *testing.T) {
	feed := nativeTestCamera(t)
	source, _ := url.Parse(feed.LocalURL())
	source.User = url.User(t.Name())
	marker := t.Name()
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unexpected redirect or relay request")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer blocked.Close()
	var requests atomic.Int32
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("X-GB28181-Password") != marker || strings.Contains(r.URL.String(), marker) || r.URL.Query().Get("channel") != "sample" {
			t.Error("media server credentials or channel were misplaced")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, blocked.URL, http.StatusFound)
			return
		}
		_ = json.NewEncoder(w).Encode(playResponse{StreamURL: source.String()})
	}))
	defer platform.Close()
	client := loopbackClient(t)
	tr := client.Transport.(*http.Transport)
	dial := tr.DialContext
	var pulls atomic.Int32
	tr.DialContext = func(ctx context.Context, network, target string) (net.Conn, error) {
		if target == source.Host {
			pulls.Add(1)
		}
		return dial(ctx, network, target)
	}
	relay := &Go2RTCClient{HTTP: blocked.Client(), BaseURL: blocked.URL}
	cfg := model.DeviceConfig{ID: "external", GB28181Channel: "sample", GB28181Password: marker, MediaServerURL: platform.URL, MediaServerPlayPath: "/redirect"}
	denied := NewGB28181Adapter(cfg, client, relay)
	defer denied.Close()
	if _, err := denied.SourceURL(t.Context()); !errors.Is(err, media.ErrSource) || requests.Load() != 1 || pulls.Load() != 0 {
		t.Fatal("redirected media request was accepted")
	}
	cfg.MediaServerPlayPath = "/open"
	gb := NewGB28181Adapter(cfg, client, relay)
	defer gb.Close()
	src, err := gb.RecordingSource(t.Context(), true)
	if err != nil || strings.Contains(src, marker) || strings.Contains(src, source.Path) || requests.Load() != 2 || pulls.Load() != 1 {
		t.Fatal("expected a single checked pull and a private local input")
	}
	assertNativePackets(t, src)
}
