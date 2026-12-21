package record

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 用本机 FFmpeg 生成 H.265 经 go2rtc 转发为 RTSP，验证真实 MP4 封装与解码。
// 启用录音但源恰好没有声音时，仍需保留视频。
func TestGo2RTCRecordIntegration(t *testing.T) {
	bin := os.Getenv("CAMERA_HUB_GO2RTC_TEST_BIN")
	if bin == "" {
		t.Skip("set CAMERA_HUB_GO2RTC_TEST_BIN for local media integration")
	}
	for _, tc := range []struct {
		name  string
		audio bool
		delay time.Duration
	}{
		{"delayed HEVC and PCMA", true, 3500 * time.Millisecond},
		{"missing audio", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, a, ctx := testRecorder(t)
			r.config.Audio, r.config.SegmentSeconds = true, 60
			dir := t.TempDir()
			ff := func(ctx context.Context, program string, args ...string) *exec.Cmd {
				cmd := exec.CommandContext(ctx, program, args...)
				cmd.Dir, cmd.Env = dir, recordEnv()
				return cmd
			}
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				select {
				case <-time.After(tc.delay):
				case <-req.Context().Done():
					return
				}
				w.Header().Set("Content-Type", "application/octet-stream")
				args := []string{"-nostdin", "-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=160x120:rate=12"}
				if tc.audio {
					args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=8000", "-c:a", "pcm_alaw")
				}
				args = append(args, "-t", "20", "-g", "12", "-c:v", "libx265", "-x265-params", "pools=1:frame-threads=1:log-level=error",
					"-preset", "ultrafast", "-tune", "zerolatency", "-flush_packets", "1", "-f", "nut", "-write_index", "0", "pipe:1")
				cmd := ff(req.Context(), "ffmpeg", args...)
				cmd.Stdout = w
				_ = cmd.Run()
			}))
			defer source.Close()
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := ln.Addr().String()
			_ = ln.Close()
			config := fmt.Sprintf(`{"app":{"modules":["http","rtsp","ffmpeg"]},"api":{"listen":""},"rtsp":{"listen":"%s"},"streams":{"test":"%s"}}`, addr, source.URL)
			relay := ff(t.Context(), bin, "-c", config)
			if err := relay.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = relay.Process.Kill(); _ = relay.Wait() }()
			deadline := time.Now().Add(5 * time.Second)
			for {
				if c, err := net.DialTimeout("tcp4", addr, 100*time.Millisecond); err == nil {
					_ = c.Close()
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("test relay did not start")
				}
				time.Sleep(50 * time.Millisecond)
			}
			a.source = "rtsp://" + addr + "/test"
			if tc.delay > 0 {
				// 设备服务先协商媒体地址，再等中继首帧。两段延迟计入同一启动预算。
				a.latency = 5 * time.Second
			}
			defer r.ForceStopAll()
			started := time.Now()
			if err := r.Start(ctx, "test", RecordOptions{Audio: true}); err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(started)
			if !r.IsRecording("test") || elapsed < a.latency+tc.delay {
				t.Fatal("reported recording before the first video frame")
			}
			time.Sleep(1200 * time.Millisecond)
			if err := r.Stop(ctx, "test"); err != nil || r.Status("test").Failure != "" {
				t.Fatal("recording did not stop cleanly")
			}
			files, err := ListRecordings(r.Config().Dir)
			if err != nil || len(files) != 1 {
				t.Fatal("expected a single MP4 capture")
			}
			path := filepath.Join(r.Config().Dir, "test", files[0].Name)
			probe, err := ff(t.Context(), "ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", path).Output()
			if err != nil || !strings.Contains(string(probe), "hevc") || strings.Contains(string(probe), "aac") != tc.audio {
				t.Fatalf("incorrect recorded codecs: %s", probe)
			}
			if err := ff(t.Context(), "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-i", path, "-f", "null", "-").Run(); err != nil {
				t.Fatal("recorded MP4 failed to decode")
			}
			t.Logf("首帧等待 %v，分片解码通过", elapsed.Round(time.Millisecond))
		})
	}
}
