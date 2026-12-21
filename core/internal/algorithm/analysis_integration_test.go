package algorithm

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

type syntheticRelay string

func (s syntheticRelay) StreamURL(context.Context) (string, error) {
	// 实际处理程序只应使用 RelayURL。
	return "http://preview.invalid/example", nil
}
func (s syntheticRelay) RelayURL(string) (string, error) { return string(s), nil }
func (s syntheticRelay) Events(context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}

// 只使用本机环回地址。FFmpeg 生成音视频，经真实 go2rtc 的 RTSP 中继回到检测任务。
func TestGo2RTCAnalysisIntegration(t *testing.T) {
	bin := os.Getenv("CAMERA_HUB_GO2RTC_TEST_BIN")
	if bin == "" {
		t.Skip("set CAMERA_HUB_GO2RTC_TEST_BIN for local media integration")
	}
	for _, codec := range []string{"libx264", "libx265"} {
		t.Run(codec, func(t *testing.T) { testRTSPAnalysis(t, bin, codec) })
	}
}

func testRTSPAnalysis(t *testing.T, bin, codec string) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	config := fmt.Sprintf(`{"app":{"modules":["rtsp"]},"api":{"listen":""},"rtsp":{"listen":"%s"},"streams":{"sample":null}}`, addr)
	server := exec.CommandContext(ctx, bin, "-c", config)
	server.Dir, server.Env = t.TempDir(), analysisEnv()
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
	for {
		if conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
			conn.Close()
			break
		}
		if ctx.Err() != nil {
			t.Fatal("local go2rtc never became ready")
		}
		time.Sleep(50 * time.Millisecond)
	}
	relay := syntheticRelay("rtsp://" + addr + "/sample")
	args := []string{"-nostdin", "-loglevel", "error", "-re",
		"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=12", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=8000",
		"-c:v", codec, "-g", "12", "-tune", "zerolatency", "-preset", "ultrafast", "-threads", "1", "-c:a", "pcm_alaw"}
	if codec == "libx265" {
		args = append(args, "-x265-params", "pools=1:frame-threads=1:log-level=error")
	}
	args = append(args, "-progress", "pipe:1", "-rtsp_transport", "tcp", "-f", "rtsp", string(relay))
	publisher := exec.CommandContext(ctx, "ffmpeg", args...)
	publisher.Dir, publisher.Env = server.Dir, analysisEnv()
	progress, err := publisher.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = publisher.Process.Kill(); _ = publisher.Wait() }()
	reader := bufio.NewReader(progress)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal("synthetic RTSP publisher failed to start")
		}
		if strings.HasPrefix(line, "progress=") {
			break
		}
	}
	go func() { _, _ = io.Copy(io.Discard, reader) }()
	device := &model.Device{ID: "sample", Protocol: model.ProtocolRTSP, Enabled: true, Capabilities: model.Capabilities{Audio: true}}
	inputs := map[string]Input{"sample": {Device: device, Adapter: relay, Relay: relay}}
	r, _ := activeRegistry(t)
	defer r.CloseAll()
	r.SetEnabledInternal(true)
	out := make(chan model.Event, 2)
	for _, tc := range []struct {
		detector string
		kind     model.EventType
	}{{"local-motion", model.EventMotion}, {"local-sound", model.EventSound}} {
		r.Sync(ctx, inputs, model.AlgorithmConfig{Enabled: true, Model: tc.detector, Confidence: 0.05}, out)
		select {
		case e := <-out:
			if e.Type != tc.kind || e.DeviceID != "sample" || e.Data["detector"] != tc.detector {
				t.Fatal("wrong event after changing analyzer")
			}
		case <-ctx.Done():
			t.Fatalf("no event from %s", tc.detector)
		}
	}
	r.Sync(ctx, nil, model.AlgorithmConfig{}, out)
	if r.Scheduled() != 0 {
		t.Fatal("analysis still running after removal")
	}
}
