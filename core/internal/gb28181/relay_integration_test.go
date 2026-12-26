package gb28181

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	"github.com/mickeyzzc/gb28181-go/psmux"
)

// 只有显式提供项目使用的 go2rtc 可执行文件才运行。FFmpeg 应在 PATH 内。
// 网络链路只使用环回临时端口，输入为合成图案和音调。
func TestGB28181Go2RTCIntegration(t *testing.T) {
	bin := os.Getenv("CAMERA_HUB_GO2RTC_TEST_BIN")
	if bin == "" {
		t.Skip("set CAMERA_HUB_GO2RTC_TEST_BIN for local GB28181 media integration")
	}
	testGBMedia(t, bin)
}

func TestGBNativeCapture(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable")
	}
	testGBMedia(t, "")
}

func testGBMedia(t *testing.T, bin string) {
	ctx, cancel := context.WithTimeout(t.Context(), 24*time.Second)
	defer cancel()
	dir := t.TempDir()
	ffmpeg := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, "ffmpeg", append([]string{"-nostdin", "-v", "error", "-xerror"}, args...)...)
		cmd.Dir, cmd.Env = dir, gbMediaTestEnv()
		out, err := cmd.Output()
		if err != nil {
			t.Fatal("local FFmpeg failed to process synthetic source", err)
		}
		return out
	}
	// 生成两个不同的 IDR，按编码器输出的访问单元分隔符切分，以 25 fps 交替发送。
	h264 := ffmpeg("-f", "lavfi", "-i", "testsrc2=size=160x120:rate=25", "-frames:v", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-threads", "1",
		"-g", "1", "-x264-params", "aud=1", "-f", "h264", "pipe:1")
	aud := []byte{0, 0, 0, 1, 9}
	if !bytes.HasPrefix(h264, aud) {
		t.Fatal("缺少 H.264 访问单元分隔符")
	}
	n := bytes.Index(h264[len(aud):], aud)
	if n < 0 {
		t.Fatal("未生成两个独立的 H.264 访问单元")
	}
	video := [][]byte{h264[:n+len(aud)], h264[n+len(aud):]}
	voice := ffmpeg("-f", "lavfi", "-i", "sine=frequency=500:sample_rate=8000:duration=0.04",
		"-ac", "1", "-c:a", "pcm_alaw", "-f", "alaw", "pipe:1")
	if len(voice) != 320 {
		t.Fatal("PCMA 测试音频应为 40 ms")
	}

	cam := loopback(t, "udp4")
	var rtspAddr string
	cam.svc.registrar = nil
	if bin != "" {
		relay, addr := gbTestRelay(t, bin, dir)
		cam.svc.registrar, rtspAddr = relay, addr
	}
	cam.register()
	cam.catalog()
	playing := make(chan error, 1)
	go func() {
		_, err := cam.svc.Play(ctx, testChannel)
		playing <- err
	}()
	port := cam.answerInvite("video", 0)
	if err := <-playing; err != nil {
		t.Fatal(err)
	}

	rtp := psmux.NewRTPPacketizer(udpCameraSocket(t), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, 1234567890, 1)
	sent := make(chan error, 1)
	go func() {
		mux := psmux.New()
		mux.SetVideoCodec("h264")
		mux.SetAudioCodec("g711a")
		tick := time.NewTicker(40 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				sent <- nil
				return
			case <-tick.C:
			}
			pts := int64(90000 + i*3600)
			ps := mux.WriteAU(video[i%2], pts, true)
			if err := rtp.Send(mux.AppendAudioPES(ps, voice, pts), pts); err != nil {
				sent <- err
				cancel()
				return
			}
		}
	}()
	defer func() {
		cancel()
		if err := <-sent; err != nil {
			t.Error(err)
		}
	}()

	adapter := protocol.NewGB28181Adapter(model.DeviceConfig{ID: "native", GB28181Channel: testChannel}, nil, nil)
	adapter.SetPlatform(cam.svc)
	defer adapter.Close()
	native, err := adapter.RecordingSource(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	withAudio, err := adapter.RecordingSource(ctx, true)
	if err != nil || withAudio == "" || withAudio != native {
		t.Fatal("有声和无声录像应共享同一个原生输入")
	}
	samples := ffmpeg("-rtsp_transport", "tcp", "-analyzeduration", "500000", "-probesize", "65536", "-i", withAudio,
		"-map", "0:a:0", "-t", "0.5", "-ar", "8000", "-ac", "1", "-f", "s16le", "pipe:1")
	if len(samples) < 3200 {
		t.Fatal("直接构造的国标适配器未保留音轨")
	}
	raw := ffmpeg("-rtsp_transport", "tcp", "-analyzeduration", "500000", "-probesize", "65536", "-i", native, "-map", "0:v:0", "-t", "0.5", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	if len(raw) < 3*160*120*3/2 {
		t.Fatal("原生录像无连续视频帧")
	}
	// 主程序使用内置国标媒体。旧中继单独保留兼容性对照。
	var localMedia string
	if bin == "" {
		a, err := protocol.NewAdapter(model.DeviceConfig{ID: "gb-test", Protocol: model.ProtocolGB28181, Enabled: true, GB28181Channel: testChannel}, &http.Client{}, nil, model.TranscodeConfig{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		gb := a.(*protocol.GB28181Adapter)
		gb.SetPlatform(cam.svc)
		defer gb.Close()
		localMedia, err = gb.MediaInput(ctx, "main")
		if err != nil {
			t.Fatal("native GB input unavailable")
		}
	} else {
		localMedia = "rtsp://" + rtspAddr + "/gb28181-" + testChannel
	}
	pcmFile := filepath.Join(dir, "synthetic.s16")
	yuv := ffmpeg("-rtsp_transport", "tcp", "-analyzeduration", "500000", "-probesize", "65536",
		"-i", localMedia,
		"-map", "0:v:0", "-t", "0.5", "-threads:v", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1",
		"-map", "0:a:0", "-t", "0.5", "-ar", "8000", "-ac", "1", "-f", "s16le", pcmFile)
	const frameSize = 160 * 120 * 3 / 2
	if len(yuv) < 3*frameSize || len(yuv)%frameSize != 0 || bytes.Equal(yuv[:len(yuv)-frameSize], yuv[frameSize:]) {
		t.Fatalf("未解码出连续变化的 160x120 画面，输出 %d 字节", len(yuv))
	}
	pcm, err := os.ReadFile(pcmFile)
	if err != nil || len(pcm) < 3200 || len(pcm)%2 != 0 {
		t.Fatalf("未解码出足够的 8 kHz PCM 音频，输出 %d 字节", len(pcm))
	}
	var previous, peak int16
	var cycles int
	for i := 0; i < len(pcm); i += 2 {
		sample := int16(binary.LittleEndian.Uint16(pcm[i:]))
		if previous <= 0 && sample > 0 {
			cycles++
		}
		peak = max(peak, sample)
		previous = sample
	}
	hz := cycles * 8000 / (len(pcm) / 2)
	if peak < 2000 || hz < 480 || hz > 520 {
		t.Fatalf("解码后音调异常，频率 %d Hz，峰值 %d", hz, peak)
	}
	t.Logf("解码 %d 帧画面、%d 个 PCM 样本，音调 %d Hz", len(yuv)/frameSize, len(pcm)/2, hz)
}

func gbMediaTestEnv() []string {
	env := []string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func gbTestRelay(t *testing.T, bin, dir string) (*protocol.Go2RTCClient, string) {
	t.Helper()
	var addrs [2]string
	// 选好两个不同端口后再一起释放，避免操作系统立即复用同一个端口。
	func() {
		for i := range addrs {
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			addrs[i] = ln.Addr().String()
		}
	}()
	// http 打开本地源，mpeg 为格式探测器注册 MPEG-TS，rtsp 只用于验证输出。
	conf := fmt.Sprintf(`{"app":{"modules":["api","http","mpeg","rtsp"]},"api":{"listen":"%s"},"rtsp":{"listen":"%s"}}`, addrs[0], addrs[1])
	cmd := exec.Command(bin, "-c", conf)
	cmd.Dir, cmd.Env = dir, gbMediaTestEnv()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	relay := &protocol.Go2RTCClient{
		BaseURL: "http://" + addrs[0], MemoryOnly: true,
		HTTP: &http.Client{
			Timeout: 2 * time.Second, Transport: &http.Transport{},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	t.Cleanup(relay.HTTP.CloseIdleConnections)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if resp, err := relay.HTTP.Get(relay.BaseURL + "/api/streams"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return relay, addrs[1]
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("go2rtc 未能在临时回环端口启动")
	return nil, ""
}
