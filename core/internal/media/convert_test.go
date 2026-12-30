package media

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

type videoBudget struct{ count atomic.Int32 }

func (b *videoBudget) TryAcquire() bool { return b.count.CompareAndSwap(0, 1) }
func (b *videoBudget) Release()         { b.count.Add(-1) }

func TestSharedConversionAndBudget(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg unavailable")
	}
	var p Pool
	defer p.Close()
	b := &videoBudget{}
	st, err := p.Open(t.Context(), "source", func(context.Context) (*Input, error) { return testFeed(t), nil })
	if err != nil {
		t.Fatal(err)
	}
	opts := PreviewOptions{Transcode: true, Limiter: b, Bitrate: "2"}
	var first *Stream
	for range 4 {
		converted, err := st.convert(t.Context(), opts, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if first != nil && first != converted {
			t.Fatal("a second video encoder was created")
		}
		first = converted
	}
	if b.count.Load() != 1 {
		t.Fatal("one encoder should consume one slot")
	}
	other, err := p.Open(t.Context(), "other", func(context.Context) (*Input, error) { return testFeed(t), nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.convert(t.Context(), opts, true, false); !errors.Is(err, ErrBudget) {
		t.Fatal("video conversion exceeded budget")
	}
	stop1 := first.Subscribe(func(*description.Media, *rtp.Packet) {})
	stop2 := first.Subscribe(func(*description.Media, *rtp.Packet) {})
	stop1()
	if first.Readers() != 1 || b.count.Load() != 1 {
		t.Fatal("removing one viewer stopped a shared conversion")
	}
	stop2()
	select {
	case <-first.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("idle conversion retained the only video slot")
	}
	if _, err = other.convert(t.Context(), opts, true, false); err != nil {
		t.Fatal("next device cannot acquire released quota", err)
	}
	p.Close()
	if b.count.Load() != 0 {
		t.Fatal("slot leaked on removal")
	}
}

func TestNegotiationSharesVideoBudgetAndLeavesRawUntouched(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var pool Pool
	defer pool.Close()
	b := &videoBudget{}
	stream, err := pool.Open(ctx, "source", func(context.Context) (*Input, error) { return testFeed(t), nil })
	if err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	_, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	if err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, compat := range []bool{false, true, true, false} {
		if _, err = stream.Answer(ctx, []byte(offer.SDP), PreviewOptions{Transcode: compat, Limiter: b}); err != nil {
			t.Fatal(err)
		}
		if compat && b.count.Load() != 1 {
			t.Fatal("compatibility flag ignored or encoder duplicated")
		}
	}
	pool.Close()
	if b.count.Load() != 0 {
		t.Fatal("encoder leaked")
	}
}

func TestReplayLocalMP4RTP(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	for _, audio := range []bool{true, false} {
		path := filepath.Join(t.TempDir(), "private filename.mp4")
		args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=15"}
		if audio {
			args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=16000", "-c:a", "aac")
		}
		args = append(args, "-c:v", "libx264", "-t", "1", "-threads", "1", "-g", "10", "-movflags", "+frag_keyframe+empty_moov+default_base_moof", path)
		if err := exec.CommandContext(ctx, "ffmpeg", args...).Run(); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		input, err := recordingInput(f, PreviewOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := input.Medias[0].Formats[0].(*format.H264); !ok {
			t.Fatal("unnecessary video conversion")
		}
		var videoPackets, audioPackets atomic.Int32
		err = input.Run(ctx, func(m *description.Media, p *rtp.Packet) {
			if m.Type == description.MediaTypeVideo && len(p.Payload) > 0 {
				videoPackets.Add(1)
			}
			if m.Type == description.MediaTypeAudio && len(p.Payload) > 0 {
				audioPackets.Add(1)
			}
		})
		input.release()
		_ = f.Close()
		if err != nil || videoPackets.Load() < 8 || (audioPackets.Load() > 0) != audio {
			t.Fatalf("replay lost tracks: video=%d audio=%d err=%v", videoPackets.Load(), audioPackets.Load(), err)
		}
	}
}

func TestEventSeekFragmentedReplay(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires FFmpeg")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "event.mp4")
	args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=10", "-f", "lavfi", "-i", "anullsrc=r=16000:cl=mono", "-c:a", "aac", "-c:v", "libx264", "-threads", "1", "-t", "6", "-g", "10", "-bf", "0", "-sc_threshold", "0", "-movflags", "+frag_keyframe+empty_moov+default_base_moof", path}
	if err := exec.CommandContext(ctx, "ffmpeg", args...).Run(); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	input, err := recordingInput(f, PreviewOptions{ReplayOffset: 4300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer input.release()
	var frames, sound atomic.Int32
	err = input.Run(ctx, func(m *description.Media, p *rtp.Packet) {
		if m.Type == description.MediaTypeVideo && p.Marker {
			frames.Add(1)
		}
		if m.Type == description.MediaTypeAudio {
			sound.Add(1)
		}
	})
	if err != nil || frames.Load() < 16 || frames.Load() > 22 || sound.Load() < 75 || sound.Load() > 115 {
		t.Fatalf("seek failed: %v frames=%d audio=%d", err, frames.Load(), sound.Load())
	}
}
