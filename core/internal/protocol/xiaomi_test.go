package protocol

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

// TestXiaomiFullURLNotDoublePrefixed 验证登录向导回填的完整 xiaomi:// 地址不会被二次拼接。
// fork 只有在 URL 带 userinfo 时才会注入云凭据，scheme 重复会直接导致拉流失败。
func TestXiaomiFullURLNotDoublePrefixed(t *testing.T) {
	var source string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		source = r.URL.Query().Get("src")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	fullURL := "xiaomi://user1:cn@192.168.1.5?did=did-1&model=model-1"
	cfg := model.DeviceConfig{
		ID:             "dev",
		Protocol:       model.ProtocolXiaomi,
		XiaomiDeviceID: fullURL,
	}
	go2rtc := &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client()}
	adapter := NewXiaomiAdapter(cfg, go2rtc, false, "H264", NewTranscodeLimiter(1))
	if _, err := adapter.StreamURL(context.Background()); err != nil {
		t.Fatalf("注册流失败: %v", err)
	}
	if strings.Count(source, "xiaomi://") != 1 {
		t.Fatalf("scheme 不应重复，实际 src=%s", source)
	}
	if !strings.Contains(source, "user1:cn@192.168.1.5") || !strings.Contains(source, "did=did-1") {
		t.Fatalf("完整 URL 的用户信息丢失，实际 src=%s", source)
	}
}

// TestXiaomiTranscodeSlotReleased 验证 HIGH-03 修复：
// 小米适配器删除/重建时归还转码额度，避免额度只增不减。
func TestXiaomiTranscodeSlotReleased(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := server.Client()
	go2rtc := &Go2RTCClient{BaseURL: server.URL, HTTP: client}
	limiter := NewTranscodeLimiter(1)
	cfg := model.DeviceConfig{
		ID:             "dev",
		Protocol:       model.ProtocolXiaomi,
		XiaomiDeviceID: "device-placeholder",
		TranscodeH264:  true,
	}
	adapter := NewXiaomiAdapter(cfg, go2rtc, true, "H264", limiter)

	if _, err := adapter.StreamURL(context.Background()); err != nil {
		t.Fatalf("注册流失败: %v", err)
	}
	if limiter.Used() != 1 {
		t.Fatalf("应占用 1 个转码额度，实际 %d", limiter.Used())
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("关闭适配器失败: %v", err)
	}
	if limiter.Used() != 0 {
		t.Fatalf("Close 后应归还额度，实际仍占用 %d", limiter.Used())
	}

	// 重建适配器后可再次获得额度，证明无泄漏。
	rebuilt := NewXiaomiAdapter(cfg, go2rtc, true, "H264", limiter)
	if _, err := rebuilt.StreamURL(context.Background()); err != nil {
		t.Fatalf("重建后注册流失败: %v", err)
	}
	if limiter.Used() != 1 {
		t.Fatalf("重建后应重新占用额度，实际 %d", limiter.Used())
	}
	_ = rebuilt.Close()
}

// TestTranscodeLimiterCapacity 验证并发额度和上限。
func TestTranscodeLimiterCapacity(t *testing.T) {
	limiter := NewTranscodeLimiter(1)
	if !limiter.TryAcquire() {
		t.Fatal("首次获取额度应成功")
	}
	if limiter.TryAcquire() {
		t.Fatal("额度上限为 1，第二次获取应失败")
	}
	limiter.Release()
	if !limiter.TryAcquire() {
		t.Fatal("归还后应可再次获取")
	}
}

func TestXiaomiRecordingRelay(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer server.Close()
	a := NewXiaomiAdapter(model.DeviceConfig{ID: "cam", XiaomiDeviceID: "123"}, &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client()}, false, "", nil)
	got, err := a.SourceURL(context.Background())
	if err != nil || got != "rtsp://127.0.0.1:8554/cam" {
		t.Fatal("expected local RTSP relay")
	}
}

func TestXiaomiTranscodePreservesOriginal(t *testing.T) {
	var deleted string
	sources := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPatch:
			sources[r.URL.Query().Get("name")] = r.URL.Query().Get("src")
		case http.MethodDelete:
			deleted = r.URL.Query().Get("src")
		default:
			t.Error("expected in-memory registration")
		}
	}))
	defer server.Close()
	client := &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client(), MemoryOnly: true}
	limiter := NewTranscodeLimiter(1)
	cfg := model.DeviceConfig{ID: "original", XiaomiDeviceID: "xiaomi://camera.invalid?did=example&model=test&transcode=H264", TranscodeH264: true}
	a := NewXiaomiAdapter(cfg, client, true, "H264", limiter)
	preview, err := a.StreamURL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	name := a.PreviewStreamName()
	if name == cfg.ID || preview != client.StreamURL(name) || sources[name] != "ffmpeg:original#video=h264#audio=opus" {
		t.Fatal("H.264 preview missing")
	}
	raw, err := a.SourceURL(t.Context())
	if err != nil || raw != "rtsp://127.0.0.1:8554/original" || sources[cfg.ID] != "xiaomi://camera.invalid?did=example&model=test" || len(sources) != 2 {
		t.Error("original media source not preserved")
	}
	if _, err := a.StreamURL(t.Context()); err != nil || limiter.Used() != 1 {
		t.Error("refresh must reuse the same slot")
	}
	cfg.ID = "second"
	b := NewXiaomiAdapter(cfg, client, true, "H264", limiter)
	if _, err := b.StreamURL(t.Context()); err != nil || b.PreviewStreamName() != "second" || limiter.Used() != 1 {
		t.Error("capacity fallback missing")
	}
	if err := a.Close(); err != nil || deleted != name || limiter.Used() != 0 {
		t.Error("preview not released")
	}
	if _, err := a.StreamURL(t.Context()); !errors.Is(err, model.ErrDisabled) {
		t.Error("closed adapter reacquired a slot")
	}
	if _, err := b.StreamURL(t.Context()); err != nil || b.PreviewStreamName() == "second" || limiter.Used() != 1 {
		t.Error("free slot was not reused")
	}
	_ = b.Close()
}

func TestXiaomiFailedRegistrationReleasesSlot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Query().Get("src"), "ffmpeg:") {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client := &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client(), MemoryOnly: true}
	limiter := NewTranscodeLimiter(1)
	cfg := model.DeviceConfig{ID: "cam", XiaomiDeviceID: "xiaomi://camera.invalid?did=example", TranscodeH264: true}
	adapter := NewXiaomiAdapter(cfg, client, true, "H264", limiter)
	if _, err := adapter.StreamURL(t.Context()); err == nil || limiter.Used() != 0 || adapter.PreviewStreamName() != "cam" {
		t.Error("failed registration should release quota")
	}
	if raw, err := adapter.SourceURL(t.Context()); err != nil || !strings.HasSuffix(raw, "/cam") {
		t.Error("preview failure must not disable recording")
	}
	for _, invalid := range []string{"cam#query", "other://source", "../name", "a b"} {
		cfg.ID = invalid
		if _, err := NewXiaomiAdapter(cfg, client, true, "H264", limiter).StreamURL(t.Context()); err == nil {
			t.Error("invalid stream name accepted")
		}
	}
}

func TestXiaomiTalkAudioFormats(t *testing.T) {
	for _, tc := range []struct {
		name        string
		description string
		probe       string
	}{
		{"alaw", "PCMA/8000", ""},
		{"alaw16k", "PCMA/16000", "pcm_alaw,16000,1"},
		{"opus", "OPUS/48000/2", "opus,48000,2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.probe != "" {
				if _, err := exec.LookPath("ffmpeg"); err != nil {
					t.Skip("ffmpeg unavailable")
				}
				if _, err := exec.LookPath("ffprobe"); err != nil {
					t.Skip("ffprobe unavailable")
				}
			}
			pull := make(chan *http.Response, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				switch r.Method {
				case http.MethodGet:
					if query.Get("src") != "original" || !query.Has("audio") {
						t.Error("must probe original stream")
					}
					_, _ = io.WriteString(w, `{"producers":[{"medias":["audio, recvonly, PCMU/8000","audio, sendonly, `+tc.description+`"]}]}`)
				case http.MethodPost:
					if query.Get("dst") != "original" {
						t.Error("talk must target the original Xiaomi producer")
					}
					fetch := &http.Client{Timeout: 5 * time.Second}
					resp, err := fetch.Get(query.Get("src"))
					if err != nil || resp.StatusCode != 200 {
						t.Error("failed to open audio source")
						w.WriteHeader(500)
						return
					}
					pull <- resp
				default:
					t.Error("unexpected request")
				}
			}))
			defer server.Close()
			a := NewXiaomiAdapter(model.DeviceConfig{ID: "original"}, &Go2RTCClient{HTTP: server.Client(), BaseURL: server.URL}, true, "H264", nil)
			defer a.Close()
			if err := a.Talk(t.Context(), true); err != nil {
				t.Fatal(err)
			}
			resp := <-pull
			defer resp.Body.Close()
			sample := make([]byte, 6400)
			for i := range sample {
				sample[i] = byte(i * 13)
			}
			if err := a.WriteTalkAudio(t.Context(), sample); err != nil {
				t.Fatal(err)
			}
			if tc.probe == "" {
				data := make([]byte, len(sample)+44)
				if _, err := io.ReadFull(resp.Body, data); err != nil || string(data[:4]) != "RIFF" || data[20] != 6 || data[24] != 0x40 || data[25] != 0x1f || !bytes.Equal(data[44:], sample) {
					t.Fatal("invalid PCMA/WAV output")
				}
			} else {
				data := make([]byte, 1024)
				if _, err := io.ReadFull(resp.Body, data); err != nil {
					t.Fatal("missing NUT data")
				}
				probe := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-show_entries", "stream=codec_name,sample_rate,channels", "-of", "csv=p=0", "-i", "pipe:0")
				probe.Stdin = bytes.NewReader(data)
				result, err := probe.Output()
				if err != nil || strings.TrimSpace(string(result)) != tc.probe {
					t.Fatalf("unexpected NUT encoding %q: %v", result, err)
				}
			}
			if err := a.Talk(t.Context(), false); err != nil {
				t.Fatal(err)
			}
		})
	}
}
