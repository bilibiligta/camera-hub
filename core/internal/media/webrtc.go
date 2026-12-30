package media

// Adapted from Pion WebRTC examples/rtp-to-webrtc (MIT). No external STUN/TURN
// or signaling service. Tracks are output-only and released with their source.
import (
	"context"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/logging"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

type Limiter interface {
	TryAcquire() bool
	Release()
}

type PreviewOptions struct {
	ReplayOffset time.Duration
	Transcode    bool
	Bitrate      string
	Limiter      Limiter
}

func codec(f format.Format) webrtc.RTPCodecCapability {
	c := webrtc.RTPCodecCapability{ClockRate: uint32(f.ClockRate())}
	switch f := f.(type) {
	case *format.H264:
		c.MimeType = webrtc.MimeTypeH264
		c.SDPFmtpLine = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
	case *format.H265:
		c.MimeType = webrtc.MimeTypeH265
	case *format.VP8:
		c.MimeType = webrtc.MimeTypeVP8
	case *format.VP9:
		c.MimeType = webrtc.MimeTypeVP9
	case *format.G711:
		if f.SampleRate == 8000 && f.ChannelCount == 1 {
			c.MimeType = webrtc.MimeTypePCMA
			if f.MULaw {
				c.MimeType = webrtc.MimeTypePCMU
			}
		}
	case *format.Opus:
		c.MimeType = webrtc.MimeTypeOpus
		c.Channels = 2
	}
	return c
}

type outputTrack struct {
	media   *description.Media
	payload uint8
	track   *webrtc.TrackLocalStaticRTP
}

func allowICEPeer(ip net.IP, passiveIPv6 bool) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 100 && v4[1]&192 == 64
	}
	// Only globally allocated IPv6 unicast space, and only with passive ICE.
	return passiveIPv6 && len(ip) == net.IPv6len && ip[0]&0xe0 == 0x20
}

func localPeer(passiveIPv6 bool) (*webrtc.PeerConnection, error) {
	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	if ports := strings.TrimSpace(os.Getenv("CAMERA_HUB_ICE_UDP_RANGE")); ports != "" {
		first, last, ok := strings.Cut(ports, "-")
		low, e1 := strconv.ParseUint(first, 10, 16)
		high, e2 := strconv.ParseUint(last, 10, 16)
		if !ok || e1 != nil || e2 != nil || low < 1024 || high < low ||
			settings.SetEphemeralUDPPortRange(uint16(low), uint16(high)) != nil {
			return nil, ErrSource
		}
	}
	if passiveIPv6 {
		settings.SetLite(true)
	} else {
		settings.SetICETimeouts(8*time.Second, 16*time.Second, 2*time.Second)
	}
	settings.SetRemoteIPFilter(func(ip net.IP) bool {
		return allowICEPeer(ip, passiveIPv6)
	})
	logger := logging.NewDefaultLoggerFactory()
	logger.Writer = io.Discard
	settings.LoggerFactory = logger
	api := webrtc.NewAPI(webrtc.WithSettingEngine(settings))
	return api.NewPeerConnection(webrtc.Configuration{})
}

func newTrack(pc *webrtc.PeerConnection, codec webrtc.RTPCodecCapability, kind string) (*webrtc.TrackLocalStaticRTP, error) {
	t, err := webrtc.NewTrackLocalStaticRTP(codec, kind, "camera-hub")
	if err != nil {
		return nil, ErrFormat
	}
	sender, err := pc.AddTrack(t)
	if err != nil {
		return nil, ErrFormat
	}
	go func() {
		b := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(b); err != nil {
				return
			}
		}
	}()
	return t, nil
}

type attachFunc func(context.Context, *webrtc.PeerConnection, <-chan struct{}) (func(), error)

func answer(ctx, life context.Context, offer []byte, attach attachFunc) ([]byte, error) {
	if ctx.Err() != nil || life.Err() != nil {
		return nil, ErrClosed
	}
	passiveIPv6 := strings.EqualFold(strings.TrimSpace(os.Getenv("CAMERA_HUB_ICE_IPV6")), "true")
	remote := webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: string(offer)}
	if passiveIPv6 {
		// Pion can select an unverified candidate pair when both peers declare ICE-lite.
		// Require the browser to run full ICE and initiate authenticated checks.
		desc, err := remote.Unmarshal()
		if err != nil {
			return nil, ErrFormat
		}
		for _, attr := range desc.Attributes {
			if strings.EqualFold(strings.TrimSpace(attr.Key), "ice-lite") {
				return nil, ErrFormat
			}
		}
	}
	pc, err := localPeer(passiveIPv6)
	if err != nil {
		return nil, ErrSource
	}
	peerCtx, cancel := context.WithCancel(life)
	success := false
	cleanup := func() {}
	defer func() {
		if !success {
			cancel()
			cleanup()
			_ = pc.Close()
		}
	}()
	var connected sync.Once
	online := make(chan struct{})
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			connected.Do(func() { close(online) })
		case webrtc.PeerConnectionStateClosed, webrtc.PeerConnectionStateFailed:
			cancel()
		}
	})
	if err = pc.SetRemoteDescription(remote); err != nil {
		return nil, ErrFormat
	}
	finish, err := attach(peerCtx, pc, online)
	if err != nil {
		return nil, err
	}
	if finish != nil {
		cleanup = finish
	}
	a, err := pc.CreateAnswer(nil)
	if err != nil {
		return nil, ErrFormat
	}
	ready := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(a); err != nil {
		return nil, ErrFormat
	}
	select {
	case <-ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-peerCtx.Done():
		return nil, ErrClosed
	}
	if pc.LocalDescription() == nil || peerCtx.Err() != nil || ctx.Err() != nil {
		return nil, ErrClosed
	}
	response := []byte(pc.LocalDescription().SDP)
	if !strings.Contains(string(response), "a=candidate:") {
		return nil, ErrSource
	}
	success = true
	go func() {
		defer pc.Close()
		defer cleanup()
		defer cancel()
		// 预览在 12 秒后切到 HTTP。未连通的 ICE 先释放转码资源，
		// 为信令往返、编码器清理和兼容预览预留时间。已连通会话不受影响。
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		select {
		case <-online:
			<-peerCtx.Done()
		case <-timer.C:
		case <-peerCtx.Done():
		}
	}()
	return response, nil
}

func (s *Stream) Answer(ctx context.Context, offer []byte, opts PreviewOptions) ([]byte, error) {
	return s.answerPeer(ctx, offer, opts, false)
}

// AnswerExclusive is for a private playback position. No later viewer can
// reuse this upstream, so end it with the peer instead of waiting for idle GC.
func (s *Stream) AnswerExclusive(ctx context.Context, offer []byte, opts PreviewOptions) ([]byte, error) {
	response, err := s.answerPeer(ctx, offer, opts, true)
	if err != nil {
		s.cancel()
	}
	return response, err
}

func (s *Stream) answerPeer(ctx context.Context, offer []byte, opts PreviewOptions, exclusive bool) ([]byte, error) {
	if !s.touch() {
		return nil, ErrClosed
	}
	raw := strings.ToLower(string(offer))
	return answer(ctx, s.life, offer, func(peerCtx context.Context, pc *webrtc.PeerConnection, _ <-chan struct{}) (func(), error) {
		tracks := make(map[*Stream][]outputTrack)
		video, audio := false, false
		used := map[description.MediaType]bool{}
		var directVideo *outputTrack
		var directCodec webrtc.RTPCodecCapability
		for _, m := range s.input.Medias {
			if m.IsBackChannel || used[m.Type] || !strings.Contains(raw, "m="+string(m.Type)+" ") {
				continue
			}
			if m.Type == description.MediaTypeVideo {
				video = true
			}
			if m.Type == description.MediaTypeAudio {
				audio = true
			}
			for _, f := range m.Formats {
				c := codec(f)
				if c.MimeType == "" || !strings.Contains(raw, strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(c.MimeType, "video/"), "audio/"))+"/") {
					continue
				}
				if m.Type == description.MediaTypeVideo && opts.Transcode {
					directVideo = &outputTrack{media: m, payload: f.PayloadType()}
					directCodec = c
					break
				}
				t, err := newTrack(pc, c, string(m.Type))
				if err != nil {
					return nil, err
				}
				tracks[s] = append(tracks[s], outputTrack{media: m, payload: f.PayloadType(), track: t})
				used[m.Type] = true
				break
			}
		}
		needVideo := video && !used[description.MediaTypeVideo]
		needAudio := audio && !used[description.MediaTypeAudio] && strings.Contains(raw, "opus/")
		if needVideo && !strings.Contains(raw, "h264/") && directVideo == nil {
			return nil, ErrFormat
		}
		if needVideo || needAudio {
			var converted *Stream
			var err error
			if !needVideo || strings.Contains(raw, "h264/") {
				converted, err = s.convert(ctx, opts, needVideo, needAudio)
			} else {
				err = ErrBudget
			}
			if err != nil && needVideo && directVideo != nil {
				// 额度不足时能直放就复用原流，不能直放时明确返回错误。
				directVideo.track, err = newTrack(pc, directCodec, "video")
				if err != nil {
					return nil, err
				}
				tracks[s] = append(tracks[s], *directVideo)
				if needAudio {
					converted, err = s.convert(ctx, opts, false, true)
				}
			}
			if err != nil {
				return nil, err
			}
			if converted != nil {
				for _, m := range converted.input.Medias {
					f := m.Formats[0]
					t, err := newTrack(pc, codec(f), string(m.Type))
					if err != nil {
						return nil, err
					}
					tracks[converted] = append(tracks[converted], outputTrack{media: m, payload: f.PayloadType(), track: t})
				}
			}
		}
		if (!video && strings.Contains(raw, "m=video ")) || len(tracks) == 0 {
			return nil, ErrFormat
		}
		var detach []func()
		for stream, list := range tracks {
			if stream != s {
				go func() {
					select {
					case <-peerCtx.Done():
					case <-stream.Done():
						_ = pc.Close()
					}
				}()
			}
			detach = append(detach, stream.Subscribe(func(m *description.Media, p *rtp.Packet) {
				for _, item := range list {
					if m == item.media && p.PayloadType == item.payload {
						_ = item.track.WriteRTP(p)
					}
				}
			}))
		}
		return func() {
			for _, stop := range detach {
				stop()
			}
			if exclusive {
				s.cancel()
			}
		}, nil
	})
}
