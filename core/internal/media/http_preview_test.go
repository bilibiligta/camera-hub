package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/pion/webrtc/v4"
)

func TestHTTPPreviewOnlyLocal(t *testing.T) {
	for _, raw := range []string{"rtsp://localhost:8554/stream", "rtsp://[::1]:8554/stream", "rtsp://127.0.0.1:8554/stream"} {
		if _, err := previewSource(raw); err != nil {
			t.Fatal("valid loopback rejected")
		}
		if err := WriteHTTPPreview(t.Context(), raw, io.Discard, true, nil); !errors.Is(err, ErrBudget) {
			t.Fatal("missing quota was bypassed")
		}
	}
	for _, raw := range []string{"rtsp://localhost:8554/stream?x=y", "rtsp://127.0.0.1:8554/stream#x", "rtsp://192.0.2.1:8554/stream", "rtsp://user@localhost:8554/stream", "rtsp://localhost:8554/a/b", "rtsp://localhost:8554/../a", "rtsp://localhost:0/stream", "rtsp://localhost:8554/%73tream", "http://localhost:8554/stream"} {
		if _, err := HTTPPreviewNeedsTranscode(t.Context(), raw); !errors.Is(err, ErrSource) {
			t.Fatal("invalid source accepted by probe")
		}
		if err := WriteHTTPPreview(t.Context(), raw, io.Discard, true, nil); !errors.Is(err, ErrSource) {
			t.Fatal("invalid source accepted by playback")
		}
	}
}

type previewCapture struct {
	bytes.Buffer
	cancel  context.CancelFunc
	flushes int
}

func TestHTTPPreviewEarlyExit(t *testing.T) {
	const local = "rtsp://localhost:8554/stream"
	budget := &videoBudget{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := HTTPPreviewNeedsTranscode(ctx, local); !errors.Is(err, context.Canceled) {
		t.Fatal("probe did not honor cancellation")
	}
	if err := WriteHTTPPreview(ctx, local, io.Discard, true, budget); !errors.Is(err, context.Canceled) || budget.count.Load() != 0 {
		t.Fatal("cancelled preview occupied quota")
	}
	t.Setenv("PATH", t.TempDir())
	if err := WriteHTTPPreview(t.Context(), local, io.Discard, true, budget); !errors.Is(err, ErrSource) || budget.count.Load() != 0 {
		t.Fatal("unavailable FFmpeg leaked quota")
	}
}

func TestHTTPPreviewSlotHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &videoBudget{}
		b.TryAcquire()
		time.AfterFunc(350*time.Millisecond, b.Release)
		if err := acquirePreviewSlot(t.Context(), b); err != nil || b.count.Load() != 1 {
			t.Fatal("previous encoder did not release quota for fallback")
		}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(70*time.Millisecond, cancel)
		if err := acquirePreviewSlot(ctx, b); !errors.Is(err, context.Canceled) || b.count.Load() != 1 {
			t.Fatal("waiting request ignored cancellation or released another viewer")
		}
		started := time.Now()
		if err := acquirePreviewSlot(t.Context(), b); !errors.Is(err, ErrBudget) || time.Since(started) > 3*time.Second || b.count.Load() != 1 {
			t.Fatal("encoder wait must be bounded and retain active viewers")
		}
		b.Release()
	})
}

func (c *previewCapture) Flush() { c.flushes++ }
func (c *previewCapture) Write(p []byte) (int, error) {
	n, err := c.Buffer.Write(p)
	if bytes.Count(c.Bytes(), []byte("moof")) >= 4 {
		c.cancel()
	}
	return n, err
}

func TestHTTPPreviewMedia(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs FFmpeg")
	}
	t.Setenv("CAMERA_HUB_PREVIEW_VAAPI", "0")
	for _, tc := range []struct {
		name        string
		hevc, audio bool
	}{{"copyAudio", false, true}, {"copySilent", false, false}, {"hevcAudio", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			file := filepath.Join(t.TempDir(), "fixture.mp4")
			args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10"}
			if tc.audio {
				args = append(args, "-f", "lavfi", "-i", "sine=frequency=455:sample_rate=16000", "-c:a", "aac")
			}
			if tc.hevc {
				args = append(args, "-c:v", "libx265", "-x265-params", "pools=none:frame-threads=1:bframes=0:log-level=error", "-tag:v", "hvc1")
			} else {
				args = append(args, "-c:v", "libx264")
			}
			args = append(args, "-t", "18", "-threads", "1", "-preset", "ultrafast", "-g", "6", "-bf", "0", "-movflags", "+frag_keyframe+empty_moov+default_base_moof", file)
			if err := exec.CommandContext(ctx, "ffmpeg", args...).Run(); err != nil {
				t.Fatal("fixture generation failed")
			}
			f, err := os.Open(file)
			if err != nil {
				t.Fatal("unable to open fixture")
			}
			defer f.Close()
			var pool Pool
			defer pool.Close()
			stream, err := pool.Open(ctx, "fixture", func(context.Context) (*Input, error) { return recordingInput(f, PreviewOptions{}) })
			if err != nil {
				t.Fatal(err)
			}
			transcode, err := HTTPPreviewNeedsTranscode(ctx, stream.LocalURL())
			if err != nil || transcode != tc.hevc || stream.Readers() != 0 {
				t.Fatal("probe failed or left playback open")
			}
			b := &videoBudget{}
			if !tc.hevc {
				b.TryAcquire()
			} else {
				// 模拟仅转发网页的代理。收到 WebRTC 应答但不建立 ICE，
				// 等待同一画面在唯一的编码额度下切换到 HTTP。
				t.Setenv("CAMERA_HUB_ICE_IPV6", "true")
				pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
				if err != nil {
					t.Fatal("create test browser")
				}
				defer pc.Close()
				if _, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo); err != nil {
					t.Fatal("create video receiver")
				}
				offer, err := pc.CreateOffer(nil)
				if err != nil {
					t.Fatal("create browser offer")
				}
				if _, err = stream.Answer(ctx, []byte(offer.SDP), PreviewOptions{Transcode: true, Limiter: b}); err != nil || b.count.Load() != 1 {
					t.Fatal("WebRTC did not acquire video quota")
				}
				deadline := time.Now().Add(12 * time.Second)
				for b.count.Load() != 0 && time.Now().Before(deadline) {
					time.Sleep(50 * time.Millisecond)
				}
				if b.count.Load() != 0 {
					t.Fatal("unconnected ICE kept quota past HTTP fallback")
				}
			}
			run, stop := context.WithCancel(ctx)
			defer stop()
			buf := &previewCapture{cancel: stop}
			err = WriteHTTPPreview(run, stream.LocalURL(), buf, transcode, b)
			if !errors.Is(err, context.Canceled) || buf.flushes < 4 || (b.count.Load() == 0) != tc.hevc {
				t.Fatalf("streaming or cleanup failed: %v bytes=%d flushes=%d slots=%d", err, buf.Len(), buf.flushes, b.count.Load())
			}
			var init fmp4.Init
			if err = init.Unmarshal(bytes.NewReader(buf.Bytes())); err != nil {
				t.Fatal("missing fragmented MP4 init")
			}
			var avc, aac bool
			for _, track := range init.Tracks {
				switch track.Codec.(type) {
				case *codecs.H264:
					avc = true
				case *codecs.MPEG4Audio:
					aac = true
				}
			}
			if !avc || aac != tc.audio {
				t.Fatal("wrong output codecs")
			}
			// 读取完整分片，模拟播放器在下一分片到达前解码。
			end := bytes.LastIndex(buf.Bytes(), []byte("moof")) - 4
			check := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", "pipe:0", "-map", "0:v:0", "-map", "0:a:0?", "-f", "framecrc", "pipe:1")
			check.Stdin = bytes.NewReader(buf.Bytes()[:end])
			decoded, err := check.Output()
			if err != nil || !bytes.Contains(decoded, []byte("\n0,")) || bytes.Contains(decoded, []byte("\n1,")) != tc.audio {
				t.Fatal("cannot decode streamed MP4")
			}
			deadline := time.Now().Add(2 * time.Second)
			for stream.Readers() != 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if stream.Readers() != 0 {
				t.Fatal("cancellation left upstream RTSP reader open")
			}
		})
	}
}
