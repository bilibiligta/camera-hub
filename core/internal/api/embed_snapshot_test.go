package api

import (
	"bytes"
	"context"
	"image/jpeg"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

func TestEmbedSnapshotNativeAuthorizedCached(t *testing.T) {
	feed := syntheticInput(t)
	var source media.Pool
	defer source.Close()
	input, err := source.Open(t.Context(), "fixture", func(context.Context) (*media.Input, error) { return feed, nil })
	if err != nil {
		t.Fatal(err)
	}
	s, _, dir := newTestServer(t)
	defer s.hub.Close()
	hits := rejectRelay(t, s.hub)
	cfg := model.DeviceConfig{ID: "fixture", Name: "QA", Enabled: true, Protocol: model.ProtocolRTSP, RTSPURL: input.LocalURL()}
	if err = s.hub.AddDevice(withAdmin(t.Context(), "qa"), cfg); err != nil {
		t.Fatal(err)
	}
	mgr, err := NewEmbedTokenManager(filepath.Join(dir, "embed_tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.SetEmbedTokens(mgr)
	_, live := createTestToken(t, mgr, []string{EmbedFeatureLive}, []string{"127.0.0.1"}, []string{"fixture"}, 0)
	_, wrong := createTestToken(t, mgr, []string{EmbedFeatureLive}, []string{"127.0.0.1"}, []string{"other"}, 0)
	_, noLive := createTestToken(t, mgr, []string{EmbedFeatureAlarm}, []string{"127.0.0.1"}, []string{"fixture"}, 0)
	const route = "/api/v1/embed/devices/fixture/snapshot"
	for _, tc := range []struct {
		method, token string
		want          int
	}{{"GET", "", 401}, {"GET", wrong, 403}, {"GET", noLive, 403}, {"POST", live, 405}} {
		if code := embedRequest(s, tc.method, route, tc.token, "127.0.0.1").Code; code != tc.want {
			t.Fatalf("scope %d, want %d", code, tc.want)
		}
	}
	if input.Readers() != 0 {
		t.Fatal("denied snapshot opened a media connection")
	}
	var group sync.WaitGroup
	images := make([][]byte, 6)
	for i := range images {
		group.Add(1)
		go func() {
			defer group.Done()
			w := embedRequest(s, http.MethodGet, route, live, "127.0.0.1")
			if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" || w.Header().Get("Cache-Control") != "private, no-store" {
				t.Errorf("snapshot status %d", w.Code)
				return
			}
			images[i] = w.Body.Bytes()
		}()
	}
	group.Wait()
	for _, data := range images {
		decoded, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil || decoded.Bounds().Dx() > 640 || !bytes.Equal(data, images[0]) {
			t.Fatal("invalid or inconsistent shared snapshot")
		}
	}
	if hits.Load() != 0 || input.Readers() != 1 {
		t.Fatal("expected only one native source and no relay")
	}
	again := embedRequest(s, http.MethodGet, route, live, "127.0.0.1")
	if !bytes.Equal(again.Body.Bytes(), images[0]) {
		t.Fatal("thumbnail cache missed")
	}
	if code := embedRequest(s, http.MethodGet, route, wrong, "127.0.0.1").Code; code != 403 {
		t.Fatal("cached image ignored device scope")
	}
	if err := s.hub.DeleteDevice(withAdmin(t.Context(), "qa"), "fixture"); err != nil {
		t.Fatal(err)
	}
	if code := embedRequest(s, http.MethodGet, route, live, "127.0.0.1").Code; code != 404 {
		t.Fatal("cached image survived device removal")
	}
}

func TestSnapshotReaderCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache snapshotCache
		adapter := &nativePreview{}
		var calls atomic.Int32
		release := make(chan struct{})
		stopped := make(chan struct{}, 2)
		capture := func(ctx context.Context) ([]byte, error) {
			calls.Add(1)
			select {
			case <-ctx.Done():
				stopped <- struct{}{}
				return nil, ctx.Err()
			case <-release:
				return []byte{1}, nil
			}
		}
		read := func(ctx context.Context) chan error {
			done := make(chan error, 1)
			go func() {
				data, err := cache.get(ctx, "fixture", adapter, capture)
				if err == nil && !bytes.Equal(data, []byte{1}) {
					t.Error("missing frame")
				}
				done <- err
			}()
			synctest.Wait()
			return done
		}
		first, cancelFirst := context.WithCancel(t.Context())
		second, cancelSecond := context.WithCancel(t.Context())
		a, b := read(first), read(second)
		cancelFirst()
		synctest.Wait()
		if len(a) != 1 || <-a != context.Canceled || len(b) != 0 || len(stopped) != 0 {
			t.Error("first disconnect should detach only its own reader")
		}
		cancelSecond()
		synctest.Wait()
		if len(b) != 1 || <-b != context.Canceled || len(stopped) != 1 || calls.Load() != 1 {
			t.Error("last disconnect should stop exactly one capture")
		}
		close(release)
		if err := <-read(t.Context()); err != nil || calls.Load() != 2 {
			t.Fatal("new request inherited an abandoned capture")
		}
	})
}

func TestSnapshotQueuedCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache snapshotCache
		adapter := &nativePreview{}
		release := make(chan struct{})
		var calls atomic.Int32
		capture := func(ctx context.Context) ([]byte, error) {
			calls.Add(1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return []byte{1}, nil
			}
		}
		var wg sync.WaitGroup
		for _, id := range []string{"a", "b"} {
			wg.Go(func() {
				if _, err := cache.get(t.Context(), id, adapter, capture); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		wg.Go(func() {
			if _, err := cache.get(ctx, "queued", adapter, capture); err != context.Canceled {
				t.Errorf("queued request returned %v", err)
			}
		})
		synctest.Wait()
		cancel()
		synctest.Wait()
		if cache.entries["queued"] != nil {
			t.Error("abandoned queue entry still occupies a slot")
		}
		close(release)
		wg.Wait()
		synctest.Wait()
		if calls.Load() != 2 || len(cache.slots) != 0 {
			t.Fatal("queued request started a decoder or leaked a slot")
		}
	})
}

func TestSnapshotConcurrencyBound(t *testing.T) {
	var cache snapshotCache
	var active, peak atomic.Int32
	var wg sync.WaitGroup
	adapter := &nativePreview{Adapter: protocol.Adapter(nil)}
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, err := cache.get(t.Context(), string(rune('a'+i)), adapter, func(ctx context.Context) ([]byte, error) {
				n := active.Add(1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				time.Sleep(10 * time.Millisecond)
				active.Add(-1)
				return []byte{1}, nil
			})
			if err != nil || len(data) != 1 {
				t.Error("snapshot request failed")
			}
		}()
	}
	wg.Wait()
	if peak.Load() == 0 || peak.Load() > 2 {
		t.Fatalf("concurrent snapshot decoders %d", peak.Load())
	}
}
