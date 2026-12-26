package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/pion/rtp"
)

func TestHEVCRecordingWithAAC(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	t.Setenv("CAMERA_HUB_PREVIEW_VAAPI", "0")
	name := filepath.Join(t.TempDir(), "video.mp4")
	if err := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=510:sample_rate=16000", "-t", "1.2", "-c:v", "libx265", "-x265-params", "pools=none:frame-threads=1:bframes=0:log-level=error",
		"-threads", "1", "-preset", "ultrafast", "-tag:v", "hvc1", "-c:a", "aac", "-movflags", "+frag_keyframe+empty_moov+default_base_moof", name).Run(); err != nil {
		t.Fatal("could not generate HEVC/AAC fixture")
	}
	for _, compat := range []bool{false, true} {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		budget := &videoBudget{}
		in, err := recordingInput(f, PreviewOptions{Limiter: budget, Transcode: compat})
		if err != nil {
			f.Close()
			t.Fatal(err)
		}
		_, isHEVC := in.Medias[0].Formats[0].(*format.H265)
		_, isAVC := in.Medias[0].Formats[0].(*format.H264)
		if isHEVC == compat || isAVC != compat || (budget.count.Load() == 1) != compat {
			t.Error("incorrect HEVC passthrough or conversion slot")
		}
		var video, audio atomic.Int32
		err = in.Run(ctx, func(m *description.Media, p *rtp.Packet) {
			if len(p.Payload) < 1 {
				return
			}
			if m.Type == description.MediaTypeVideo && p.Marker {
				video.Add(1)
			}
			if m.Type == description.MediaTypeAudio && p.PayloadType == 111 {
				audio.Add(1)
			}
		})
		in.release()
		f.Close()
		if err != nil || video.Load() < 9 || audio.Load() < 32 || budget.count.Load() != 0 {
			t.Fatalf("HEVC compat %t video %d audio %d budget %d err %v", compat, video.Load(), audio.Load(), budget.count.Load(), err)
		}
	}
}

func TestSharedAACAudioOnly(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=570:sample_rate=16000:duration=1",
		"-c:a", "aac", "-ac", "1", "-f", "adts", "pipe:1").Output()
	var aac mpeg4audio.ADTSPackets
	if err != nil || aac.Unmarshal(raw) != nil || len(aac) < 12 {
		t.Fatal("missing AAC fixture")
	}
	first := aac[0]
	f := &format.MPEG4Audio{PayloadTyp: 97, ProfileLevelID: 1, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3,
		Config: &mpeg4audio.AudioSpecificConfig{Type: first.Type, SampleRate: first.SampleRate, ChannelConfig: first.ChannelConfig}}
	enc, err := f.CreateEncoder()
	if err != nil {
		t.Fatal(err)
	}
	track := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{f}}
	input := &Input{Medias: []*description.Media{track}, Run: func(ctx context.Context, send Sink) error {
		ticker := time.NewTicker(time.Millisecond * 64)
		defer ticker.Stop()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
			packets, err := enc.Encode([][]byte{aac[i%len(aac)].AU})
			if err != nil {
				return err
			}
			for _, p := range packets {
				p.Timestamp += uint32(i * 1024)
				send(track, p)
			}
		}
	}}
	var pool Pool
	defer pool.Close()
	st, err := pool.Open(ctx, "aac", func(context.Context) (*Input, error) { return input, nil })
	if err != nil {
		t.Fatal(err)
	}
	b := &videoBudget{}
	opts := PreviewOptions{Limiter: b}
	converted, err := st.convert(ctx, opts, false, true)
	if err != nil {
		t.Fatal(err)
	}
	reused, err := st.convert(ctx, opts, false, true)
	if err != nil || converted != reused || b.count.Load() != 0 {
		t.Fatal("audio-only conversion must be shared and free of video slots")
	}
	frames := make(chan struct{}, 10)
	unsub := converted.Subscribe(func(m *description.Media, p *rtp.Packet) {
		if m.Type == description.MediaTypeAudio && p.PayloadType == 111 && len(p.Payload) > 1 {
			select {
			case frames <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()
	for range 8 {
		select {
		case <-frames:
		case <-ctx.Done():
			t.Fatal("AAC audio-only conversion timed out")
		case <-converted.Done():
			t.Fatal("Opus conversion closed early")
		}
	}
}
