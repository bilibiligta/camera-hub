package algorithm

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/model"
)

func TestVisionScheduling(t *testing.T) {
	t.Setenv("CAMERA_HUB_VISION_SOCKET", "configured")
	synctest.Test(t, func(t *testing.T) {
		r, _ := activeRegistry(t)
		r.SetEnabledInternal(true)
		s := camera("room", model.ProtocolONVIF)
		s.setAudio(false)
		out := make(chan model.Event, 4)
		cfg := selectedFallback(t, `{"room":["local-human","local-face","local-baby-cover","local-motion"]}`)
		sync := func() {
			r.Sync(t.Context(), inputsFor(s), cfg, out)
			synctest.Wait()
		}
		sync()
		_, active := r.Coverage()
		if r.Scheduled() != 2 || !slices.Equal(active["room"], []string{"local-baby-cover", "local-face", "local-human", "local-motion"}) {
			t.Fatalf("expected a single shared video job and native subscription, got %d jobs, %v", r.Scheduled(), active)
		}
		s.sendEvent(model.Event{Type: model.EventHuman})
		synctest.Wait()
		sync()
		observed, active := r.Coverage()
		if !slices.Equal(observed["room"], []model.EventType{model.EventHuman}) ||
			!slices.Equal(active["room"], []string{"local-baby-cover", "local-face", "local-motion"}) {
			t.Fatalf("native person detection suppressed unrelated analysis: %v %v", observed, active)
		}
	})
}

func TestVisionConcurrentHealth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip("Unix socket unavailable", err)
	}
	defer l.Close()
	t.Setenv("CAMERA_HUB_VISION_SOCKET", path)
	var requests atomic.Int32
	started := make(chan struct{})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(time.Second))
			var header [5]byte
			if _, err := io.ReadFull(c, header[:]); err == nil && header == [5]byte{'C', 'H', 'V', '1', 0} {
				var bits byte
				if requests.Add(1) == 1 {
					close(started)
					time.Sleep(120 * time.Millisecond)
					bits = 1
				}
				_, _ = c.Write([]byte{'C', 'H', 'V', '1', bits})
				_ = binary.Write(c, binary.LittleEndian, [3]float32{-1, -1, -1})
			}
			c.Close()
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan map[string]bool, 1)
	go func() { first <- VisionAvailable(ctx) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("health request missing")
	}
	results := make(chan map[string]bool, 8)
	for range cap(results) {
		go func() { results <- VisionAvailable(t.Context()) }()
	}
	cancel()
	if len(<-first) != 0 {
		t.Fatal("canceled caller received readiness")
	}
	for range cap(results) {
		got := <-results
		if !got["local-human"] || got["local-face"] || got["local-baby-cover"] {
			t.Fatal("concurrent caller missed the shared worker response")
		}
		delete(got, "local-human")
	}
	if requests.Load() != 1 {
		t.Fatal("duplicate probes queued behind inference")
	}
	if got := VisionAvailable(t.Context()); len(got) != 3 || got["local-human"] || requests.Load() != 2 {
		t.Fatal("removed model still reported ready")
	}
	l.Close()
	if len(VisionAvailable(t.Context())) != 0 {
		t.Fatal("worker loss masked by previous result")
	}
}

func TestVisionStalledProbeExpires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip("Unix socket unavailable", err)
	}
	defer l.Close()
	t.Setenv("CAMERA_HUB_VISION_SOCKET", path)
	finished := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			finished <- err
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		_, err = io.Copy(io.Discard, c)
		finished <- err
	}()
	start := time.Now()
	if len(VisionAvailable(t.Context())) != 0 || time.Since(start) > 1500*time.Millisecond {
		t.Fatal("stalled health probe did not fail within its own budget")
	}
	if err := <-finished; err != nil {
		t.Fatal("probe did not release the connection")
	}
}

func TestVisionEvents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip("Unix socket unavailable", err)
	}
	defer l.Close()
	t.Setenv("CAMERA_HUB_VISION_SOCKET", path)
	// Two frames per second for motion. The vision worker receives only one per second.
	const bytesPerFrame = 640 * 360 * 3
	calls := make(chan byte, 8)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			var header [5]byte
			if _, err := io.ReadFull(conn, header[:]); err != nil || string(header[:4]) != "CHV1" {
				conn.Close()
				continue
			}
			calls <- header[4]
			if header[4] != 0 {
				if _, err := io.CopyN(io.Discard, conn, bytesPerFrame); err != nil {
					conn.Close()
					continue
				}
			}
			_, _ = conn.Write([]byte{'C', 'H', 'V', '1', 7})
			_ = binary.Write(conn, binary.LittleEndian, [3]float32{.91, .89, .98})
			conn.Close()
		}
	}()
	base := make([]byte, bytesPerFrame)
	bright := bytes.Repeat([]byte{240}, bytesPerFrame)
	out := make(chan model.Event, 16)
	cfg := model.AlgorithmConfig{Model: "local-motion,local-human,local-face,local-baby-cover", Confidence: .8}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err = analyze(ctx, bytes.NewReader(bytes.Join([][]byte{base, bright, base, bright}, nil)), "room", cfg, out, nil)
	if !errors.Is(err, io.EOF) || len(out) != 4 || len(calls) != 2 || <-calls != 7 || <-calls != 7 {
		t.Fatalf("shared analysis, cooldown or sampling failed: events=%d calls=%d err=%v", len(out), len(calls), err)
	}
	want := map[model.EventType]string{"motion": "local-motion", "human": "local-human", "face_recognized": "local-face", "baby_face_covered": "local-baby-cover"}
	for len(out) > 0 {
		event := <-out
		score, valid := event.Data["score"].(float64)
		if event.DeviceID != "room" || event.Data["detector"] != want[event.Type] || event.Timestamp.IsZero() || !valid ||
			math.IsNaN(score) || score < .8 || score > 1 || len(event.Data) != 2 {
			t.Fatal("event lacks minimal approved metadata")
		}
		delete(want, event.Type)
	}
	if len(want) != 0 {
		t.Fatal("model output was confused with another detection")
	}
}
