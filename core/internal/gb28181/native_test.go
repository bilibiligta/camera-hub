package gb28181

import (
	"bytes"
	"context"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/media"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

func TestNativeTrackChangeRequiresFreshDescription(t *testing.T) {
	for _, change := range []string{"video", "audio", "late-audio", "aac-rate"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBroadcaster()
				nativeKey(b)
				voice := bytes.Repeat([]byte{0xd5}, 160)
				if change == "aac-rate" {
					b.audio("aac", voice, []byte{0x12, 0x08}, 90000, 1024)
				} else if change != "late-audio" {
					b.audio("g711a", voice, nil, 90000, 160)
				}
				old, err := b.nativeInput(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer old.Close()
				switch change {
				case "video":
					b.video([][]byte{{0x40, 1, 0x0c}, {0x42, 1, 3}, {0x44, 1, 4}, {0x26, 1, 7}}, 93600, true, true)
				case "late-audio":
					b.audio("g711a", voice, nil, 93600, 160)
				default:
					b.audio("aac", voice, []byte{0x11, 0x88}, 93600, 1024)
				}
				life, stop := context.WithTimeout(t.Context(), time.Second)
				defer stop()
				err = old.Run(life, func(m *description.Media, p *rtp.Packet) {
					if m.Type == description.MediaTypeAudio || p.Timestamp != 90000 {
						t.Error("forwarded new codec under obsolete RTP description")
					}
				})
				if err != media.ErrClosed || len(b.subscribers) != 0 {
					t.Fatal("stale reader still held after track change")
				}
				next, err := b.nativeInput(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer next.Close()
				if len(next.Medias) != 2 {
					t.Fatal("missing audio after renegotiation")
				}
				if change == "video" {
					if _, ok := next.Medias[0].Formats[0].(*format.H265); !ok {
						t.Fatal("missing H.265 after video change")
					}
				} else if change != "late-audio" && next.Medias[1].Formats[0].ClockRate() != 48000 {
					t.Fatal("missing new AAC sample rate")
				}
				if change == "audio" || change == "aac-rate" {
					b.audio("aac", voice, []byte{0x11, 0x88}, 180000, 1024)
				} else {
					b.audio("g711a", voice, nil, 180000, 160)
				}
				run, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				var gotVideo, gotAudio bool
				_ = next.Run(run, func(m *description.Media, p *rtp.Packet) {
					if m.Type == description.MediaTypeVideo {
						gotVideo = gotVideo || p.Marker
						return
					}
					payload := p.Payload
					if aac, ok := m.Formats[0].(*format.MPEG4Audio); ok {
						dec, err := aac.CreateDecoder()
						if err != nil {
							t.Fatal(err)
						}
						aus, err := dec.Decode(p)
						if err != nil || len(aus) != 1 {
							t.Fatal("cannot depacketize new AAC track")
						}
						payload = aus[0]
					}
					gotAudio = bytes.Equal(payload, voice) && p.Timestamp == uint32(2*m.Formats[0].ClockRate())
					cancel()
				})
				if !gotAudio || !gotVideo || len(b.subscribers) != 0 {
					t.Fatal("fresh reader failed to deliver both tracks or release its subscription")
				}
			})
		})
	}
}

func TestNativeFeedCarriesG711AndVideo(t *testing.T) {
	for _, hevc := range []bool{false, true} {
		b := newBroadcaster()
		nalus := [][]byte{{0x67, 0x42, 0xc0, 0x1e}, {0x68, 0xce}, {0x65, 0x88}}
		if hevc {
			nalus = [][]byte{{0x40, 1, 0x0c}, {0x42, 1, 3}, {0x44, 1, 4}, {0x26, 1, 7}}
		}
		b.video(nalus, 90000, true, hevc)
		b.audio("g711a", bytes.Repeat([]byte{0xd5}, 160), nil, 90000, 160)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		in, err := b.nativeInput(ctx)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if len(in.Medias) != 2 {
			cancel()
			t.Fatal("missing GB audio")
		}
		if _, ok := in.Medias[1].Formats[0].(*format.G711); !ok {
			cancel()
			t.Fatal("expected actual G.711 audio")
		}
		voice := bytes.Repeat([]byte{0x2a}, 160)
		b.audio("g711a", voice, nil, 91800, len(voice))
		var video, audio bool
		_ = in.Run(ctx, func(m *description.Media, p *rtp.Packet) {
			if m.Type == description.MediaTypeVideo && p.Timestamp == 90000 && p.Marker {
				video = true
			}
			if m.Type == description.MediaTypeAudio && p.Timestamp == 8160 && bytes.Equal(p.Payload, voice) {
				audio = true
			}
			if video && audio {
				cancel()
			}
		})
		cancel()
		in.Close()
		if !video || !audio || len(b.subscribers) != 0 {
			t.Fatal("media missing or receiver leaked")
		}
	}
}

func TestNativeFeedCancelBeforeKeyframe(t *testing.T) {
	b := newBroadcaster()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if in, err := b.nativeInput(ctx); in != nil || err == nil || len(b.subscribers) != 0 {
		t.Fatal("cancelled subscription retained")
	}
}
