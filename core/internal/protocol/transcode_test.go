package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestIdleXiaomiReleasesNativeSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var busy atomic.Bool
		busy.Store(true)
		var deletes atomic.Int32
		transport := onvifMemoryTransport(func(w http.ResponseWriter, r *http.Request, _ string) {
			switch r.Method {
			case http.MethodPatch:
			case http.MethodGet:
				if busy.Load() {
					io.WriteString(w, `{"consumers":[{}]}`)
				} else {
					io.WriteString(w, `{"consumers":[]}`)
				}
			case http.MethodDelete:
				deletes.Add(1)
			}
		})
		client := &Go2RTCClient{BaseURL: "http://relay.invalid", HTTP: &http.Client{Transport: transport}, MemoryOnly: true}
		l := NewTranscodeLimiter(1)
		if _, err := l.Preview(t.Context(), client, "xiaomi"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(26 * time.Second)
		synctest.Wait()
		if deletes.Load() != 0 || l.Used() != 1 {
			t.Fatal("active relay released")
		}
		busy.Store(false)
		time.Sleep(11 * time.Second)
		synctest.Wait()
		if deletes.Load() != 1 || !l.TryAcquire() {
			t.Fatal("idle Xiaomi preview blocked native conversion")
		}
		l.Release()
	})
}

// 新发起的 WebRTC 协商可能尚无消费者。只有确认通道空闲或已经丢失，
// 才能把这一个名额交给新设备。模拟 go2rtc 的空切片及 nil 切片两种响应。
func TestTranscodePreviewReclaim(t *testing.T) {
	for _, tc := range []struct {
		name                                           string
		status                                         int
		body                                           string
		fresh, remove, reuse, failRegister, failDelete bool
	}{
		{name: "negotiating", fresh: true},
		{name: "active", status: 200, body: `{"consumers":[{"type":"webrtc"}]}`},
		{name: "idle", status: 200, body: `{"consumers":[]}`, remove: true, reuse: true},
		{name: "never watched", status: 200, body: `{"consumers":null}`, remove: true, reuse: true},
		{name: "relay restarted", status: 404, reuse: true},
		{name: "unavailable", status: 503},
		{name: "missing field", status: 200, body: `{"producers":[]}`},
		{name: "malformed", status: 200, body: `{"consumers":[]`},
		{name: "wrong type", status: 200, body: `{"consumers":0}`},
		{name: "trailing data", status: 200, body: `{"consumers":[]}{"consumers":[{}]}`},
		{name: "redirect", status: 302},
		{name: "deletion refused", status: 200, body: `{"consumers":[]}`, remove: true, failDelete: true},
		{name: "new registration failed", status: 200, body: `{"consumers":[]}`, remove: true, reuse: true, failRegister: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const old = ".camera-hub-h264-old"
			var probed, removed, registered atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/streams" {
					t.Error("followed relay redirect")
					http.NotFound(w, r)
					return
				}
				q := r.URL.Query()
				switch r.Method {
				case http.MethodGet:
					if q.Get("src") != old || len(q) != 1 {
						t.Error("probe should inspect just the old alias")
					}
					probed.Store(true)
					if tc.status == http.StatusFound {
						w.Header().Set("Location", "/other")
					}
					w.WriteHeader(max(200, tc.status))
					_, _ = io.WriteString(w, tc.body)
				case http.MethodDelete:
					if q.Get("src") != old || !probed.Load() {
						t.Error("only confirmed idle previews may be deleted")
					}
					removed.Store(true)
					if tc.failDelete {
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				case http.MethodPatch:
					registered.Store(true)
					if q.Get("name") != ".camera-hub-h264-new" || q.Get("src") != "ffmpeg:new#video=h264#audio=opus" {
						t.Error("invalid preview registration")
					}
					if tc.failRegister {
						http.Error(w, "sensitive upstream details", 503)
					}
				default:
					t.Error("unexpected relay call")
				}
			}))
			defer server.Close()
			client := &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client(), MemoryOnly: true}
			l := NewTranscodeLimiter(1)
			if !l.TryAcquire() {
				t.Fatal("no initial slot")
			}
			l.previews[old] = time.Time{}
			if tc.fresh {
				l.previews[old] = time.Now()
			}
			got, err := l.Preview(t.Context(), client, "new")
			if probed.Load() == tc.fresh || removed.Load() != tc.remove || registered.Load() != tc.reuse {
				t.Fatalf("probed=%t removed=%t registered=%t", probed.Load(), removed.Load(), registered.Load())
			}
			if tc.failRegister {
				if err == nil || strings.Contains(err.Error(), "sensitive") || got != "" || l.Used() != 0 || len(l.previews) != 0 {
					t.Fatal("failed transfer left a slot behind or exposed relay details")
				}
				return
			}
			want := "new"
			if tc.reuse {
				want = ".camera-hub-h264-new"
			}
			_, kept := l.previews[old]
			if err != nil || got != want || kept == tc.reuse || l.Used() != 1 || len(l.previews) != 1 {
				t.Fatalf("preview=%q, err=%v, kept old=%t, slots=%d", got, err, kept, l.Used())
			}
		})
	}
}

func TestTranscodePreviewConcurrentRefresh(t *testing.T) {
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Error("unexpected request during negotiation")
		}
		if fail.Load() {
			w.WriteHeader(503)
		}
	}))
	defer server.Close()
	client := &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client(), MemoryOnly: true}
	l := NewTranscodeLimiter(1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := l.Preview(ctx, client, "cancelled"); !errors.Is(err, context.Canceled) || l.Used() != 0 {
		t.Error("cancelled preview attempted registration")
	}
	fail.Store(true)
	if _, err := l.Preview(t.Context(), client, "first"); err == nil || l.Used() != 0 {
		t.Fatal("first registration failure leaked a slot")
	}
	fail.Store(false)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if name, err := l.Preview(t.Context(), client, "first"); err != nil || name != ".camera-hub-h264-first" {
				t.Error("concurrent refresh failed to share the same preview")
			}
		})
	}
	wg.Wait()
	fail.Store(true)
	if _, err := l.Preview(t.Context(), client, "first"); err == nil || l.Used() != 1 {
		t.Error("transient failure discarded a possible active viewer")
	}
	if name, err := l.Preview(t.Context(), client, "second"); err != nil || name != "second" {
		t.Error("expected original stream at capacity")
	}
	fail.Store(false)
	l.DropPreview("first")
	if name, err := l.Preview(t.Context(), client, "second"); err != nil || name == "second" {
		t.Fatal("closed stream held its quota")
	}
	l.DropPreview("first")
	if l.Used() != 1 {
		t.Fatal("repeated close released the wrong slot")
	}
	l.DropPreview("second")
	if l.Used() != 0 {
		t.Fatal("slot leaked")
	}
}

func TestTranscodeIdleGo2RTCIntegration(t *testing.T) {
	client := localMediaTestServer(t)
	l := NewTranscodeLimiter(1)
	// 只查询注册表，不探测音视频。无需拉取任何设备或云端数据。
	old, err := l.Preview(t.Context(), client, "first")
	if err != nil {
		t.Fatal(err)
	}
	l.previews[old] = time.Time{}
	if name, err := l.Preview(t.Context(), client, "second"); err != nil || name != ".camera-hub-h264-second" || l.Used() != 1 {
		t.Fatal("real relay did not recycle the idle preview")
	}
	resp, err := client.HTTP.Get(client.BaseURL + "/api/streams?src=" + url.QueryEscape(old))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatal("stale alias survived eviction in go2rtc")
	}
}

// 关闭了麦克风采集的相机可能只发 H.265，不得因为请求 Opus 而丢失画面。
func TestTranscodeVideoOnlyGo2RTCIntegration(t *testing.T) {
	client := localMediaTestServer(t)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		ff := exec.CommandContext(r.Context(), "ffmpeg", "-nostdin", "-v", "error", "-re", "-f", "lavfi",
			"-i", "testsrc2=size=160x120:rate=12", "-t", "6", "-g", "12", "-c:v", "libx265",
			"-x265-params", "pools=1:frame-threads=1:log-level=error", "-preset", "ultrafast", "-tune", "zerolatency",
			"-an", "-flush_packets", "1", "-f", "nut", "-write_index", "0", "pipe:1")
		ff.Stdout = relayHTTPWriter{w, http.NewResponseController(w)}
		_ = ff.Run()
	}))
	defer source.Close()
	if err := client.EnsureStream(t.Context(), "video-only", source.URL); err != nil {
		t.Fatal(err)
	}
	name, err := NewTranscodeLimiter(1).Preview(t.Context(), client, "video-only")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.HTTP.Get(client.BaseURL + "/api/streams?video=h264&audio=opus&src=" + url.QueryEscape(name))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var stream struct{ Producers []struct{ Medias []string } }
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&stream) != nil || len(stream.Producers) == 0 {
		t.Fatalf("video-only media probe failed (%d)", resp.StatusCode)
	}
	medias := strings.ToUpper(strings.Join(stream.Producers[0].Medias, " "))
	if !strings.Contains(medias, "H264") || strings.Contains(medias, "AUDIO") {
		t.Error("expected just a single H.264 video track")
	}
}

func TestUnlimitedTranscodes(t *testing.T) {
	for _, max := range []int{0, 20} {
		l := NewTranscodeLimiter(max)
		n := 20
		if max == 0 {
			n = 256
		}
		for range n {
			if !l.TryAcquire() {
				t.Fatal("unexpected limit")
			}
		}
		if l.Used() != n || (max > 0 && l.TryAcquire()) {
			t.Fatal("wrong active count")
		}
		for range n + 1 {
			l.Release()
		}
		if l.Used() != 0 {
			t.Fatal("leak")
		}
	}
}
