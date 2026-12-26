package gb28181

import (
	"context"
	"errors"
	"time"

	"camera-hub/internal/media"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/pion/rtp"
)

// OpenNative 接收本平台已解复用的 PS 数据，不经过 HTTP TS 或外部中继。
func (s *Service) OpenNative(ctx context.Context, channel string) (*media.Input, error) {
	state, err := s.openMedia(ctx, channel, false)
	if err != nil {
		return nil, err
	}
	return state.feed.nativeInput(ctx)
}

type packetize func([]byte) ([]*rtp.Packet, error)

func nativeVideo(hevc bool, params [][]byte) (format.Format, packetize, error) {
	var video format.Format
	var pack func([][]byte) ([]*rtp.Packet, error)
	if hevc {
		f := &format.H265{PayloadTyp: 96}
		if len(params) == 3 {
			f.VPS, f.SPS, f.PPS = params[0], params[1], params[2]
		}
		enc, err := f.CreateEncoder()
		if err != nil {
			return nil, nil, err
		}
		enc.PayloadMaxSize = 1150
		video, pack = f, enc.Encode
	} else {
		f := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
		if len(params) == 3 {
			f.SPS, f.PPS = params[1], params[2]
		}
		enc, err := f.CreateEncoder()
		if err != nil {
			return nil, nil, err
		}
		enc.PayloadMaxSize = 1150
		video, pack = f, enc.Encode
	}
	return video, func(data []byte) ([]*rtp.Packet, error) {
		var access h264.AnnexB
		if err := access.Unmarshal(data); err != nil {
			return nil, err
		}
		return pack(access)
	}, nil
}

func nativeAudio(kind byte, config []byte) (format.Format, packetize) {
	switch kind {
	case tsPCMA:
		f := &format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}
		enc, err := f.CreateEncoder()
		if err == nil {
			return f, enc.Encode
		}
	case tsAAC:
		var cfg mpeg4audio.AudioSpecificConfig
		if cfg.Unmarshal(config) != nil {
			return nil, nil
		}
		f := &format.MPEG4Audio{PayloadTyp: 97, ProfileLevelID: 1, Config: &cfg, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3}
		enc, err := f.CreateEncoder()
		if err != nil {
			return nil, nil
		}
		return f, func(data []byte) ([]*rtp.Packet, error) {
			var packets mpeg4audio.ADTSPackets
			if err := packets.Unmarshal(data); err != nil || len(packets) != 1 {
				return nil, media.ErrFormat
			}
			return enc.Encode([][]byte{packets[0].AU})
		}
	}
	return nil, nil
}

const nativeVideoTimeout = 15 * time.Second

func (b *broadcaster) nativeInput(ctx context.Context) (*media.Input, error) {
	ch, done, unsubscribe := b.subscribeFrames()
	if ch == nil {
		return nil, media.ErrClosed
	}
	ready := false
	defer func() {
		if !ready {
			unsubscribe()
		}
	}()

	var key mediaFrame
	timeout := time.NewTimer(nativeVideoTimeout)
	defer timeout.Stop()
	for !key.key {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
			return nil, media.ErrClosed
		case <-timeout.C:
			return nil, errors.New("国标等待视频关键帧超时")
		case frame, ok := <-ch:
			if !ok {
				return nil, media.ErrClosed
			}
			key = frame
		}
	}
	timeout.Reset(500 * time.Millisecond)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		return nil, media.ErrClosed
	case <-b.audioReady:
	case <-timeout.C:
	}

	b.mu.Lock()
	hevc, params, kind := b.videoType == tsHEVC, b.params, b.audioType
	config := append([]byte(nil), b.audioConfig...)
	b.mu.Unlock()
	v, videoPackets, err := nativeVideo(hevc, params)
	if err != nil {
		return nil, media.ErrFormat
	}
	video := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{v}}
	medias := []*description.Media{video}
	a, audioPackets := nativeAudio(kind, config)
	var audio *description.Media
	if a != nil {
		audio = &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{a}}
		medias = append(medias, audio)
	}

	// The setup context expires at handoff. Only the reader and Run's own
	// context govern the lifetime of the established input.
	stopped := func(life context.Context) error {
		if err := life.Err(); err != nil {
			return err
		}
		select {
		case <-done:
			return media.ErrClosed
		default:
			return nil
		}
	}
	if err := stopped(ctx); err != nil {
		return nil, err
	}
	ready = true
	run := func(life context.Context, send media.Sink) error {
		defer unsubscribe()
		idle := time.NewTimer(nativeVideoTimeout)
		defer idle.Stop()
		for f := key; ; {
			if err := stopped(life); err != nil {
				return err
			}
			m, pack, ts := video, videoPackets, f.pts
			if f.audio {
				// 首个音频包迟于探测窗口时，重新协商带音频的媒体描述。
				if kind == 0 {
					return media.ErrClosed
				}
				m, pack = audio, audioPackets
				if a != nil {
					ts = f.pts * int64(a.ClockRate()) / 90000
				}
			}
			if pack != nil {
				if pkts, err := pack(f.data); err == nil && len(pkts) != 0 {
					if !f.audio {
						idle.Reset(nativeVideoTimeout)
					}
					for _, p := range pkts {
						if err := stopped(life); err != nil {
							return err
						}
						p.Timestamp += uint32(ts)
						send(m, p)
					}
				}
			}
			select {
			case <-life.Done():
				return life.Err()
			case <-done:
				return media.ErrClosed
			case <-idle.C:
				return errors.New("国标视频数据中断")
			case next, ok := <-ch:
				if !ok {
					return media.ErrClosed
				}
				f = next
			}
		}
	}
	return &media.Input{Medias: medias, Close: unsubscribe, Run: run}, nil
}
