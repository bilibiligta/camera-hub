package gb28181

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/media"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/mickeyzzc/gb28181-go/platform"
	gbsip "github.com/mickeyzzc/gb28181-go/platform/sip"
	"github.com/mickeyzzc/gb28181-go/psmux"
	"github.com/pion/rtp"
)

func nativeKey(b *broadcaster) {
	b.video([][]byte{{0x67, 0x42, 0xc0, 0x1e}, {0x68, 0xce}, {0x65, 0x88}}, 90000, true, false)
}

func TestNativeCloseDuringAudioProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBroadcaster()
		nativeKey(b)
		result := make(chan error, 1)
		go func() {
			in, err := b.nativeInput(t.Context())
			if in != nil {
				in.Close()
			}
			result <- err
		}()
		synctest.Wait()
		if len(b.subscribers) != 1 {
			t.Fatal("expected pending audio probe")
		}
		b.close()
		select {
		case err := <-result:
			if !errors.Is(err, media.ErrClosed) {
				t.Fatal("regression closed feed returned a usable input")
			}
		case <-time.After(50 * time.Millisecond):
			t.Error("regression audio probe ignored feed shutdown")
		}
	})
}

func TestNativeKeyframeTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBroadcaster()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		start := time.Now()
		in, err := b.nativeInput(ctx)
		if in != nil || err == nil || time.Since(start) > 15*time.Second || len(b.subscribers) != 0 {
			t.Fatal("regression missing keyframe held subscription until caller timeout")
		}
	})
}

func TestNativeRunStopsBeforeSending(t *testing.T) {
	for _, stop := range []string{"cancel", "close", "retire"} {
		t.Run(stop, func(t *testing.T) {
			b := newBroadcaster()
			nativeKey(b)
			b.audio("g711a", []byte{1}, nil, 90000, 1)
			in, err := b.nativeInput(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			nativeKey(b)
			want := media.ErrClosed
			switch stop {
			case "cancel":
				want = context.Canceled
				cancel()
			case "close":
				in.Close()
			case "retire":
				b.close()
			}
			count := 0
			err = in.Run(ctx, func(*description.Media, *rtp.Packet) { count++ })
			if count != 0 || !errors.Is(err, want) || len(b.subscribers) != 0 {
				t.Fatal("regression stopped input sent buffered packets or retained reader")
			}
		})
	}
}

// TCP-active allocates a receiver without opening a socket until ConnectActiveTCP.
func memoryPlay(t *testing.T) (*Service, *playState) {
	t.Helper()
	s, err := NewService(validTestConfig(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.ctx, s.cancel = context.WithCancel(t.Context())
	s.running = true
	t.Cleanup(func() { _ = s.Stop() })
	s.devices.Register(&platform.Device{ID: testDevice})
	ch := &platform.Channel{ID: testChannel}
	s.devices.RegisterChannel(testDevice, ch)
	if err := s.store.UpsertGB28181Channel(t.Context(), gbsip.GB28181Channel{ID: testChannel, DeviceID: testDevice}); err != nil {
		t.Fatal(err)
	}
	s.sessions.SetMediaTransport(func() string { return platform.MediaTCPActive })
	return s, installMemoryPlay(t, s, ch)
}

func installMemoryPlay(t *testing.T, s *Service, ch *platform.Channel) *playState {
	t.Helper()
	p := &playState{deviceID: testDevice, streamName: testChannel, feed: s.source.ensure(testChannel), started: time.Now(), ready: true}
	s.plays[testChannel] = p
	bridge := mediaBridge{s}
	video := bridge.GB28181NALUWriter(testChannel)
	audio := bridge.GB28181AudioWriter(testChannel)
	if _, err := s.sessions.Invite(ch, "", "", nil, video, func(f platform.AudioFrame) {
		audio(f.Codec, f.Data, f.Config, f.PTSTicks, f.Samples)
	}); err != nil {
		t.Fatal(err)
	}

	p.receiver = s.sessions.GetReceiver(ch.ID)
	return p
}

func TestNativeRejectsStaleReceiver(t *testing.T) {
	s, p := memoryPlay(t)
	p.started = time.Now().Add(-time.Minute)
	nativeKey(p.feed)
	p.feed.audio("g711a", []byte{1}, nil, 90000, 1)
	// There is no SIP server in this fixture. A fresh INVITE must fail cleanly.
	in, err := s.OpenNative(t.Context(), testChannel)
	if in != nil {
		in.Close()
	}
	if err == nil || !p.feed.closed || s.sessions.SessionCount() != 0 || len(s.plays) != 0 {
		t.Fatal("regression stale receiver reused without fresh invite")
	}
}

func TestNativeSharedReadersReconnectAndReap(t *testing.T) {
	s, p := memoryPlay(t)
	nativeKey(p.feed)
	p.feed.audio("g711a", []byte{1}, nil, 90000, 1)
	open := func() *media.Input {
		t.Helper()
		setup, end := context.WithCancel(t.Context())
		defer end() // media.Pool ends setup immediately after handoff.
		in, err := s.OpenNative(setup, testChannel)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	first, second := open(), open()
	first.Close()
	first.Close()
	s.reapAt(time.Now().Add(time.Hour))
	if s.sessions.SessionCount() != 1 || len(p.feed.subscribers) != 1 || p.registered {
		t.Fatal("shared receiver lost or relay registered")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sent := 0
	_ = second.Run(ctx, func(*description.Media, *rtp.Packet) { sent++; cancel() })
	second.Close()
	if sent != 1 {
		t.Fatal("setup context or cancellation affected packet handoff")
	}
	s.reapAt(p.feed.idleSince.Add(mediaIdleGrace - time.Nanosecond))
	third := open()
	third.Close()
	s.reapAt(p.feed.idleSince.Add(mediaIdleGrace))
	if s.sessions.SessionCount() != 0 || len(s.plays) != 0 || !p.feed.closed {
		t.Fatal("last reader did not release receiver at idle deadline")
	}
}

func pushNativePS(t *testing.T, writer net.Conn, mux *psmux.Muxer, i int, video, audio []byte) {
	t.Helper()
	pts := int64(90000 + i*3600)
	var ps []byte
	if video != nil {
		ps = mux.WriteAU(video, pts, true)
	}
	packet := rtp.Packet{
		Header:  rtp.Header{Version: 2, Marker: true, PayloadType: 96, SequenceNumber: uint16(i), Timestamp: uint32(pts)},
		Payload: mux.AppendAudioPES(ps, audio, pts),
	}
	raw, err := packet.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(raw); err != nil {
		t.Fatal("cannot deliver PS over RTP")
	}
	synctest.Wait()
}

func TestOpenNativeReusesReceiverAcrossTrackChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, p := memoryPlay(t)
		reader, writer := net.Pipe()
		defer reader.Close()
		defer writer.Close()
		receiver := p.receiver
		if err := receiver.Start(s.ctx, reader); err != nil {
			t.Fatal(err)
		}
		mux := psmux.New()
		mux.SetVideoCodec("h264")
		mux.SetAudioCodec("g711a")
		video := annexB([][]byte{{0x67, 0x64, 0, 0x1f}, {0x68, 0xce, 0x06}, {0x65, 0x88, 0x42}})
		audio := bytes.Repeat([]byte{0xd5}, 160)
		push := func(i int) { pushNativePS(t, writer, mux, i, video, audio) }
		open := func() *media.Input {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			in, err := s.OpenNative(ctx, testChannel)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(in.Close)
			if len(in.Medias) != 2 || s.sessions.GetReceiver(testChannel) != receiver ||
				s.sessions.SessionCount() != 1 || s.plays[testChannel] != p || p.registered {
				t.Fatal("expected two native tracks on the original receiver without relay")
			}
			return in
		}
		push(0)
		push(1)
		old := open()
		if _, ok := old.Medias[0].Formats[0].(*format.H264); !ok {
			t.Fatal("missing original H.264 track")
		}
		if _, ok := old.Medias[1].Formats[0].(*format.G711); !ok {
			t.Fatal("missing original G.711 track")
		}
		ended := make(chan error, 1)
		var received int
		go func() {
			ended <- old.Run(t.Context(), func(_ *description.Media, _ *rtp.Packet) { received++ })
		}()
		push(2)
		before := received
		mux.SetVideoCodec("h265")
		mux.SetAudioCodec("aac")
		idr := []byte{0x26, 1, 0x88, 0x42}
		video = annexB([][]byte{{0x40, 1, 0x0c}, {0x42, 1, 3}, {0x44, 1, 4}, idr})
		au := []byte{0x21, 0x43, 0x65, 0x87}
		var err error
		audio, err = (mpeg4audio.ADTSPackets{{Type: 2, SampleRate: 48000, ChannelConfig: 1, AU: au}}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		push(3)
		push(4)
		select {
		case err := <-ended:
			if !errors.Is(err, media.ErrClosed) || before == 0 || received != before {
				t.Fatal("old reader crossed track change")
			}
		case <-time.After(time.Second):
			t.Fatal("old reader held after track change")
		}
		next := open()
		old.Close()
		if _, ok := next.Medias[0].Formats[0].(*format.H265); !ok {
			t.Fatal("missing replacement H.265 track")
		}
		aac, ok := next.Medias[1].Formats[0].(*format.MPEG4Audio)
		if !ok || aac.ClockRate() != 48000 {
			t.Fatal("missing replacement AAC track")
		}
		dec, err := aac.CreateDecoder()
		if err != nil {
			t.Fatal(err)
		}
		// A cached IDR alone cannot prove the reopened reader is receiving fresh video.
		idr = []byte{0x26, 1, 0x88, 0x73}
		video = annexB([][]byte{idr})
		push(5)
		push(6)
		run, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		var gotVideo, gotAudio bool
		err = next.Run(run, func(m *description.Media, pkt *rtp.Packet) {
			if m.Type == description.MediaTypeVideo {
				gotVideo = gotVideo || pkt.Marker && bytes.Contains(pkt.Payload, idr)
			} else {
				aus, err := dec.Decode(pkt)
				gotAudio = gotAudio || err == nil && len(aus) == 1 && bytes.Equal(aus[0], au)
			}
			if gotVideo && gotAudio {
				cancel()
			}
		})
		if !errors.Is(err, context.Canceled) || !gotVideo || !gotAudio || len(p.feed.subscribers) != 0 {
			t.Fatal("replacement input lost media or failed to unsubscribe")
		}
		s.reapAt(p.feed.idleSince.Add(mediaIdleGrace - time.Nanosecond))
		if s.sessions.GetReceiver(testChannel) != receiver {
			t.Fatal("receiver released before grace period")
		}
		s.reapAt(p.feed.idleSince.Add(mediaIdleGrace))
		synctest.Wait()
		if !p.feed.closed || s.sessions.SessionCount() != 0 || len(s.plays) != 0 {
			t.Fatal("idle receiver leaked")
		}
		select {
		case <-receiver.Done():
		default:
			t.Fatal("receiver still reading after idle cleanup")
		}
	})
}

func TestNativeRTPHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, p := memoryPlay(t)
		reader, writer := net.Pipe()
		defer reader.Close()
		defer writer.Close()
		rcv := s.sessions.GetReceiver(testChannel)
		if err := rcv.Start(s.ctx, reader); err != nil {
			t.Fatal(err)
		}
		mux := psmux.New()
		mux.SetVideoCodec("h264")
		mux.SetAudioCodec("g711a")
		au := annexB([][]byte{{0x67, 0x64, 0, 0x1f}, {0x68, 0xce, 0x06}, {0x65, 0x88, 0x42}})
		voice := bytes.Repeat([]byte{0xd5}, 160)
		write := func(i int) { pushNativePS(t, writer, mux, i, au, voice) }
		write(0)
		write(1)
		const viewers = 6
		results := make(chan *media.Input, viewers)
		for range viewers {
			go func() {
				ctx, cancel := context.WithCancel(t.Context())
				in, _ := s.OpenNative(ctx, testChannel)
				cancel()
				results <- in
			}()
		}
		synctest.Wait()
		if len(results) != viewers || len(p.feed.subscribers) != viewers || s.sessions.SessionCount() != 1 {
			t.Fatal("viewers did not share a single native receiver")
		}
		write(2)
		write(3)
		for range viewers {
			in := <-results
			if in == nil {
				t.Fatal("native setup failed")
			}
			life, stop := context.WithTimeout(t.Context(), time.Second)
			var video, audio bool
			err := in.Run(life, func(m *description.Media, pkt *rtp.Packet) {
				switch m.Type {
				case description.MediaTypeVideo:
					video = video || pkt.Marker && bytes.Contains(pkt.Payload, []byte{0x65, 0x88, 0x42})
				case description.MediaTypeAudio:
					audio = audio || bytes.Equal(pkt.Payload, voice)
				}
				if audio && video {
					stop()
				}
			})
			stop()
			in.Close()
			if !errors.Is(err, context.Canceled) || !audio || !video {
				t.Fatal("missing native audio or video after PS demux")
			}
		}
		if len(p.feed.subscribers) != 0 || !s.live(testChannel, p) {
			t.Fatal("unsubscribing readers damaged the reusable receiver")
		}
		// A working audio track must not keep serving a frozen video frame.
		au = nil
		for i := 4; i < 8; i++ {
			time.Sleep(5 * time.Second)
			write(i)
		}
		if rcv.SinceLastEmission() >= time.Second || rcv.SinceLastPacket() >= time.Second {
			t.Fatal("expected ongoing audio delivery")
		}
		if s.live(testChannel, p) {
			t.Error("regression audio kept stale video session alive")
		}
		writer.Close()
		synctest.Wait()
		s.reap()
		if !p.feed.closed || len(s.plays) != 0 || s.sessions.SessionCount() != 0 {
			t.Fatal("receiver EOF left a cached keyframe available for reconnect")
		}
	})
}

func TestNativeQueuedOpenCancellation(t *testing.T) {
	for _, kind := range []string{"caller", "service"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _ := memoryPlay(t)
				if !s.channelLocks.TryLock(testChannel) {
					t.Fatal("initial lock failed")
				}
				defer s.channelLocks.Unlock(testChannel)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() {
					_, err := s.OpenNative(ctx, testChannel)
					result <- err
				}()
				synctest.Wait()
				if kind == "service" {
					s.cancel()
				} else {
					cancel()
				}
				select {
				case err := <-result:
					if !errors.Is(err, context.Canceled) {
						t.Fatal("queued call did not return context cancellation")
					}
				case <-time.After(time.Second):
					t.Fatal("queued call prevented bounded shutdown")
				}
			})
		})
	}
}

type slowRegistrar struct{ *fakeRegistrar }

func (slowRegistrar) DeleteStream(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestMediaLifecycleStopBounded(t *testing.T) {
	for _, operation := range []string{"stop", "reap"} {
		t.Run(operation, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, p := memoryPlay(t)
				s.registrar = slowRegistrar{newFakeRegistrar()}
				p.registered = true
				for _, id := range []string{"second", "third"} {
					s.plays[id] = &playState{streamName: id, feed: s.source.ensure(id), ready: true, registered: true}
				}
				start := time.Now()
				if operation == "reap" {
					s.reapAt(start.Add(mediaIdleGrace))
				} else if err := s.Stop(); err != nil {
					t.Fatal(err)
				}
				if time.Since(start) > 3*time.Second {
					t.Fatal("regression cleanup timeout multiplied by registration count")
				}
				if len(s.plays) != 0 || s.sessions.SessionCount() != 0 || !p.feed.closed {
					t.Fatal("cleanup retained a media session")
				}
			})
		})
	}
}

func TestNativeOfflineThenReconnect(t *testing.T) {
	s, old := memoryPlay(t)
	nativeKey(old.feed)
	old.feed.audio("g711a", []byte{1}, nil, 90000, 1)
	previous, err := s.OpenNative(t.Context(), testChannel)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	s.server.OnDeviceOffline(testDevice)
	if !old.feed.closed || len(old.feed.subscribers) != 0 {
		t.Fatal("offline media was not retired immediately")
	}
	s.reap()
	ch, ok := s.devices.FindChannel(testDevice, testChannel)
	if !ok {
		t.Fatal("channel metadata lost")
	}
	next := installMemoryPlay(t, s, ch)
	nativeKey(next.feed)
	next.feed.audio("g711a", []byte{2}, nil, 90000, 1)
	current, err := s.OpenNative(t.Context(), testChannel)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	previous.Close()
	s.release(testChannel, old)
	if old.feed == next.feed || next.feed.closed || len(next.feed.subscribers) != 1 || s.sessions.SessionCount() != 1 {
		t.Fatal("old reader or delayed cleanup retired replacement")
	}
}

func TestNativeStopDuringKeyframeWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, p := memoryPlay(t)
		result := make(chan error, 1)
		go func() {
			_, err := s.OpenNative(t.Context(), testChannel)
			result <- err
		}()
		synctest.Wait()
		if len(p.feed.subscribers) != 1 {
			t.Fatal("missing pending reader")
		}
		if err := s.Stop(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			if !errors.Is(err, media.ErrClosed) || len(p.feed.subscribers) != 0 {
				t.Fatal("shutdown left a pending native input")
			}
		case <-time.After(50 * time.Millisecond):
			t.Fatal("shutdown did not wake keyframe wait")
		}
	})
}

func TestNativeRejectsUnboundReplacement(t *testing.T) {
	s, old := memoryPlay(t)
	nativeKey(old.feed)
	old.feed.audio("g711a", []byte{1}, nil, 90000, 1)
	ch, _ := s.devices.FindChannel(testDevice, testChannel)
	if _, err := s.sessions.Invite(ch, "", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if s.live(testChannel, old) {
		t.Fatal("regression receiver without callbacks reused previous feed")
	}
	s.reap()
	if s.sessions.SessionCount() != 0 || !old.feed.closed {
		t.Fatal("orphan receiver was not reclaimed")
	}
}

func TestNativeFragmentCancellation(t *testing.T) {
	b := newBroadcaster()
	b.video([][]byte{append([]byte{0x65}, bytes.Repeat([]byte{0x88}, 6000)...)}, 90000, true, false)
	b.audio("g711a", []byte{1}, nil, 90000, 1)
	in, err := b.nativeInput(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sent := 0
	err = in.Run(ctx, func(_ *description.Media, pkt *rtp.Packet) {
		sent++
		if pkt.Marker {
			t.Fatal("unexpected end of fragmented frame")
		}
		cancel()
	})
	if !errors.Is(err, context.Canceled) || sent != 1 || len(b.subscribers) != 0 {
		t.Fatal("canceled reader continued sending fragments")
	}
}
