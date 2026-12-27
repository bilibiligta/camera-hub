package algorithm

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/model"
)

func TestVisionFrameStepMatchesMixedVideo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg unavailable")
	}
	render := func(name string) []byte {
		args, err := analysisArgs("rtsp://localhost/test", "test", name)
		if err != nil {
			t.Fatal("invalid analysis arguments")
		}
		filter := args[slices.Index(args, "-vf")+1]
		raw, err := exec.CommandContext(t.Context(), "ffmpeg", "-nostdin", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", "testsrc2=size=960x540:rate=20:duration=3", "-vf", filter, "-threads", "1", "-f", "rawvideo", "pipe:1").Output()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	mixed, solo := render("local-human,local-motion"), render("local-human")
	if len(mixed) != 6*visionFrameBytes || len(solo) != 3*visionFrameBytes {
		t.Fatalf("unexpected sampling: %d, %d", len(mixed), len(solo))
	}
	for i := range 3 {
		if !bytes.Equal(mixed[2*i*visionFrameBytes:(2*i+1)*visionFrameBytes], solo[i*visionFrameBytes:(i+1)*visionFrameBytes]) {
			t.Fatal("vision model would receive a different sample")
		}
	}
}

func TestAnalyzeFrames(t *testing.T) {
	const size = 160 * 90
	base := make([]byte, size)
	noise := bytes.Repeat([]byte{24}, size)
	bright := bytes.Repeat([]byte{200}, size)
	silent := make([]byte, 8000)
	loud := make([]byte, 8000)
	for i := 0; i < len(loud); i += 2 {
		binary.LittleEndian.PutUint16(loud[i:], 0x8000)
	}
	for _, tc := range []struct {
		name, detector string
		frames         [][]byte
		kind           model.EventType
	}{
		{"motion ignores noise", "local-motion", [][]byte{base, noise}, ""},
		{"movement and cooldown", "local-motion", [][]byte{base, bright, base, bright}, model.EventMotion},
		{"silence", "local-sound", [][]byte{silent, silent}, ""},
		{"signed PCM and cooldown", "local-sound", [][]byte{silent, loud, loud}, model.EventSound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := make(chan model.Event, 8)
			cfg := model.AlgorithmConfig{Model: tc.detector, Confidence: 1}
			err := analyze(t.Context(), bytes.NewReader(bytes.Join(tc.frames, nil)), "sample", cfg, out, nil)
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			if tc.kind == "" {
				if len(out) != 0 {
					t.Fatal("unexpected detection")
				}
				return
			}
			if len(out) != 1 {
				t.Fatal("missing or duplicate detection")
			}
			e := <-out
			if e.Type != tc.kind || e.DeviceID != "sample" || e.Timestamp.IsZero() || len(e.Data) != 2 ||
				e.Data["detector"] != tc.detector || e.Data["score"] != 1.0 {
				t.Fatal("wrong event or unfiltered metadata")
			}
		})
	}
	for _, cfg := range []model.AlgorithmConfig{{Model: "unknown"}, {Model: "local-motion", Confidence: math.NaN()}} {
		if !errors.Is(analyze(t.Context(), bytes.NewReader(nil), "sample", cfg, nil, nil), model.ErrUnsupported) {
			t.Fatal("invalid analyzer accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(analyze(ctx, bytes.NewReader(bright), "sample", model.AlgorithmConfig{Model: "local-motion"}, nil, nil), context.Canceled) {
		t.Fatal("did not respect cancellation")
	}
}

func TestAnalysisUsesOnlyRelay(t *testing.T) {
	t.Setenv("FFREPORT", "test-placeholder")
	t.Setenv("CAMERA_HUB_TEST_VALUE", "test-placeholder")
	t.Setenv("SUPERVISOR_TOKEN", "test-placeholder")
	if env := analysisEnv(); env == nil || strings.Contains(strings.Join(env, "\n"), "test-placeholder") {
		t.Fatal("unexpected inherited FFmpeg environment")
	}
	for _, src := range []string{
		"rtsp://sample@localhost:8554/test",
		"rtsp://localhost:8554/test?example=value",
		"rtsp://localhost:8554/other",
		"rtsp://localhost:8554/test#fragment",
		"file:///test",
	} {
		args, err := analysisArgs(src, "test", "local-motion")
		if err == nil || args != nil {
			t.Fatal("unexpected source accepted")
		}
	}
	for detector, track := range map[string]string{"local-motion": "video", "local-sound": "audio"} {
		args, err := analysisArgs("rtsp://localhost:8554/test", "test", detector)
		if err != nil || !slices.Contains(args, track) || args[len(args)-1] != "pipe:1" {
			t.Fatal("missing media track or anonymous pipe")
		}
	}
}

func TestAnalysisWaitsForCompleteSamples(t *testing.T) {
	for _, detector := range []string{"local-motion", "local-sound"} {
		t.Run(detector, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rd, wr := io.Pipe()
				defer rd.Close()
				defer wr.Close()
				out := make(chan model.Event, 1)
				done := make(chan error, 1)
				go func() {
					done <- analyze(t.Context(), rd, "sample", model.AlgorithmConfig{Model: detector, Confidence: 1}, out,
						func() { _ = rd.CloseWithError(context.DeadlineExceeded) })
				}()
				size := 160 * 90
				if detector == "local-sound" {
					size = 8000
				}
				send := func(n int) {
					t.Helper()
					if _, err := wr.Write(make([]byte, n)); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}
				time.Sleep(analysisFrameTimeout - time.Second)
				send(size)
				time.Sleep(analysisFrameTimeout - time.Second)
				send(size - 1)
				time.Sleep(time.Second)
				synctest.Wait()
				if len(done) != 1 || <-done == nil || len(out) != 0 {
					t.Fatal("partial output kept the analyzer alive or generated a false event")
				}
			})
		})
	}
}

func TestAnalysisRetriesStalledRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := activeRegistry(t)
		s := camera("sample", model.ProtocolRTSP)
		r.SetEnabledInternal(true)
		r.Sync(t.Context(), inputsFor(s), model.AlgorithmConfig{Enabled: true, Model: "local-motion"}, make(chan model.Event))
		synctest.Wait()
		time.Sleep(analysisRegistrationTimeout)
		synctest.Wait()
		if s.registrationCount() != 1 || !errors.Is(s.registration(0).Err(), context.DeadlineExceeded) || s.exitCount() != 1 {
			t.Fatal("registration did not time out")
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if s.registrationCount() != 2 || s.registration(1).Err() != nil {
			t.Fatal("detector did not retry its stream registration")
		}
		r.CloseAll()
		if s.exitCount() != 2 || r.Scheduled() != 0 {
			t.Fatal("registration survived shutdown")
		}
	})
}
