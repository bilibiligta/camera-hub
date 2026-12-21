package gb28181

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/model"
	"github.com/mickeyzzc/gb28181-go/manscdp"
	"github.com/mickeyzzc/gb28181-go/metrics"
	"github.com/mickeyzzc/gb28181-go/platform"
	"github.com/mickeyzzc/gb28181-go/psmux"
)

const lanPrefix = "CAMERA_HUB_TEST_GB_"

type lanSettings struct {
	service                 model.GB28181Config
	local, camera           netip.Addr
	device, channel, ffmpeg string
	timeout                 time.Duration
}

func lanDigits(value string, n int) bool {
	return len(value) == n && strings.Trim(value, "0123456789") == ""
}

// 只读取验收专用环境，不能从生产配置继承凭据、通配地址或自动点播。
func readLANSettings(get func(string) string) (lanSettings, error) {
	var c lanSettings
	read := func(key, fallback string) string {
		if value := get(lanPrefix + key); value != "" {
			return value
		}
		return fallback
	}
	c.local, _ = netip.ParseAddr(read("LOCAL_IP", ""))
	c.camera, _ = netip.ParseAddr(read("DEVICE_IP", ""))
	if !c.local.Is4() || !c.local.IsPrivate() || !c.camera.Is4() || !c.camera.IsPrivate() || c.local == c.camera {
		return c, errors.New("LOCAL_IP 与 DEVICE_IP 必须是不同的私网 IPv4 地址")
	}
	c.device, c.channel = read("DEVICE_ID", ""), read("CHANNEL_ID", "")
	if !lanDigits(c.device, 20) || (c.channel != "" && !lanDigits(c.channel, 20)) {
		return c, errors.New("DEVICE_ID 必填，设备和通道编号都应为 20 位数字")
	}
	sip, err1 := strconv.ParseUint(read("SIP_PORT", "15060"), 10, 16)
	rtp, err2 := strconv.ParseUint(read("RTP_PORT", "31000"), 10, 16)
	if err1 != nil || err2 != nil || sip < 1024 || rtp < 1024 || sip == rtp {
		return c, errors.New("SIP_PORT 和 RTP_PORT 必须是不同的非特权端口")
	}
	media := read("MEDIA", "udp")
	if media != "udp" && media != "tcp-passive" {
		return c, errors.New("MEDIA 仅限 udp 或 tcp-passive")
	}
	c.timeout, _ = time.ParseDuration(read("TIMEOUT", "3m"))
	if c.timeout < 10*time.Second || c.timeout > 10*time.Minute {
		return c, errors.New("TIMEOUT 应在 10s 至 10m 之间")
	}
	c.ffmpeg = read("FFMPEG", "ffmpeg")
	port := strconv.FormatUint(rtp, 10)
	c.service = model.NormalizeGB28181(model.GB28181Config{
		Enabled: true, StrictAuth: true, AllowedDeviceIDs: []string{c.device},
		ServerID: read("SERVER_ID", ""), Realm: read("REALM", ""), Password: read("PASSWORD", ""),
		SIPListen:      netip.AddrPortFrom(c.local, uint16(sip)).String(),
		MediaTransport: media, PortRange: port + "-" + port, StreamSourceListen: "127.0.0.1:0",
	})
	if c.device == c.service.ServerID || !lanDigits(c.service.Realm, 10) || validateConfig(c.service) != nil {
		return c, errors.New("请检查 SERVER_ID、REALM 与一次性注册密钥")
	}
	return c, nil
}

// 与库生成 SDP 时的本机路由选择一致。UDP 仅查询本机出口，不发送数据。
func (c lanSettings) routeMatches() bool {
	out, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(c.camera, 5060)))
	if err != nil {
		return false
	}
	defer out.Close()
	return out.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap() == c.local
}

func lanPeer(s *Service, c lanSettings) bool {
	d, ok := s.devices.Device(c.device)
	if !ok || d.Status.Load() != platform.DeviceOnline {
		return false
	}
	d.Mu.RLock()
	addr, err := netip.ParseAddrPort(d.NetAddr)
	d.Mu.RUnlock()
	return err == nil && addr.Addr().Unmap() == c.camera
}

func lanChannel(s *Service, c lanSettings, registered time.Time) (string, error) {
	rows, _ := s.store.ListGB28181Channels(context.Background(), c.device)
	var chosen string
	for _, ch := range rows {
		// REGISTER 同时写入同编号占位通道。只有后续目录更新才证明收到了真实通道。
		if ch.ID == c.device && !ch.UpdatedAt.After(registered) {
			continue
		}
		if !lanDigits(ch.ID, 20) || (c.channel != "" && ch.ID != c.channel) {
			continue
		}
		if chosen != "" {
			return "", errors.New("目录包含多个通道，请指定 CHANNEL_ID")
		}
		chosen = ch.ID
	}
	return chosen, nil
}

type lanMetrics struct {
	metrics.NoopHooks
	rejected atomic.Bool
}

func (m *lanMetrics) RegisterFail() { m.rejected.Store(true) }

func awaitLAN(ctx context.Context, ready func() bool) bool {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if ready() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
	return false
}

// 复用生产链路。国标 MPEG-TS 的 G.711 类型由 go2rtc 识别，直接交给
// FFmpeg 可能只识别出视频。只向 FFmpeg 传递环回地址和固定的临时流名。
func decodeLANMedia(t *testing.T, ctx context.Context, bin, source string) (int, int) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil || req.URL.Scheme != "http" || req.URL.Hostname() != "127.0.0.1" || req.URL.User != nil {
		return 0, 0
	}
	relay, addr := gbTestRelay(t, os.Getenv("CAMERA_HUB_GO2RTC_TEST_BIN"), t.TempDir())
	if relay.EnsureStream(ctx, "lan-media", source) != nil {
		return 0, 0
	}
	cmd := exec.CommandContext(ctx, bin, "-nostdin", "-v", "quiet", "-nostats", "-rtsp_transport", "tcp",
		"-analyzeduration", "500000", "-probesize", "512000", "-threads", "1", "-i", "rtsp://"+addr+"/lan-media?video&audio",
		"-map", "0:v:0", "-map", "0:a:0?", "-sn", "-dn", "-fps_mode", "passthrough", "-frames:v", "10", "-frames:a", "200",
		"-vf", "scale=64:36", "-threads:v", "1", "-f", "framecrc", "pipe:1")
	cmd.Env = gbMediaTestEnv()
	frames, err := cmd.Output()
	if err != nil || ctx.Err() != nil {
		return 0, 0
	}
	return bytes.Count(frames, []byte("\n0,")), bytes.Count(frames, []byte("\n1,"))
}

// TestLANRegistration 只在显式启用后监听。真机从管理页发起注册，步骤见 qa/gb-lan.md。
func TestLANRegistration(t *testing.T) {
	if os.Getenv(lanPrefix+"ENABLE") != "1" {
		t.Skip("未显式启用 GB28181 局域网注册验收")
	}
	c, err := readLANSettings(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if !c.routeMatches() {
		t.Fatal("准备失败，指定地址与本机到摄像头的出口不一致")
	}
	if _, err := exec.LookPath(os.Getenv("CAMERA_HUB_GO2RTC_TEST_BIN")); err != nil {
		t.Fatal("准备失败，未指定本地 go2rtc 测试程序")
	}
	if _, err := exec.LookPath(c.ffmpeg); err != nil {
		t.Fatal("准备失败，找不到本机 FFmpeg")
	}

	// 不输出协议库调试信息、设备详情或上游错误正文。
	filterProtocolLogs()
	prev, writer, flags := slog.Default(), log.Writer(), log.Flags()
	defer func() { slog.SetDefault(prev); log.SetOutput(writer); log.SetFlags(flags) }()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	log.SetOutput(io.Discard)
	stopCtx, interrupt := signal.NotifyContext(t.Context(), os.Interrupt)
	defer interrupt()
	ctx, cancel := context.WithTimeout(stopCtx, c.timeout)
	defer cancel()
	svc, err := NewService(c.service, nil, nil)
	if err != nil {
		t.Fatal("准备失败，无法初始化服务")
	}
	m := &lanMetrics{}
	svc.server.SetMetricsHooks(m)
	if svc.Start(ctx) != nil {
		t.Fatal("监听失败，请检查本机网卡与 SIP 端口占用")
	}
	defer func() {
		if err := svc.Stop(); err != nil || svc.sessions.SessionCount() != 0 || svc.snapshotRunning() {
			t.Error("释放失败，服务或媒体会话未完全关闭")
		} else {
			t.Log("释放完成")
		}
	}()
	t.Log("监听就绪，等待设备注册")
	var registered time.Time
	if !awaitLAN(ctx, func() bool {
		if m.rejected.Load() {
			t.Fatal("注册失败，设备未通过摘要认证")
		}
		d, _ := svc.store.GetGB28181Device(ctx, c.device)
		if d == nil || d.Status != "online" || d.RegisteredAt.IsZero() {
			return false
		}
		if !lanPeer(svc, c) {
			t.Fatal("注册失败，信令来源与指定设备不符")
		}
		registered = d.RegisteredAt
		return true
	}) {
		t.Fatal("注册未完成，超时或已取消")
	}
	t.Log("注册成功，等待设备目录")
	var channel string
	if !awaitLAN(ctx, func() bool {
		if !lanPeer(svc, c) {
			t.Fatal("目录阶段设备离线或来源改变")
		}
		channel, err = lanChannel(svc, c, registered)
		if err != nil {
			t.Fatal(err)
		}
		return channel != ""
	}) {
		t.Fatal("目录未完成，未确认指定的真实视频通道")
	}
	t.Log("目录已确认，发起点播")
	if !lanPeer(svc, c) || !c.routeMatches() {
		t.Fatal("点播前设备或路由已改变")
	}
	source, err := svc.SourceURL(ctx, channel)
	if err != nil {
		t.Fatal("点播未成功，请检查设备 INVITE 应答与媒体端口")
	}
	t.Log("点播会话已建立，等待 RTP")
	if !awaitLAN(ctx, func() bool {
		r := svc.sessions.GetReceiver(channel)
		if r == nil || !lanPeer(svc, c) {
			t.Fatal("接收 RTP 前会话中断")
		}
		return r.HasReceivedRTP()
	}) {
		t.Fatal("未收到 RTP，超时或已取消")
	}
	t.Log("已收到 RTP，检查实际视频解码")
	video, audio := decodeLANMedia(t, ctx, c.ffmpeg, source)
	t.Logf("实际解码视频帧=%d 音频帧=%d", video, audio)
	if video < 3 || !lanPeer(svc, c) {
		t.Fatal("视频解码未通过，请检查关键帧、编码与媒体传输")
	}
	if os.Getenv(lanPrefix+"REQUIRE_AUDIO") == "1" && audio == 0 {
		t.Fatal("未解码出所需的音频")
	}
	t.Log("视频解码通过，已丢弃解码帧")
}

// 以下测试不读取真机参数，也不会在局域网监听。
func TestLANSettingsGuards(t *testing.T) {
	values := map[string]string{"LOCAL_IP": "10.254.254.1", "DEVICE_IP": "10.254.254.2",
		"DEVICE_ID": testDevice, "PASSWORD": "synthetic-only"}
	read := func(key string) string { return values[strings.TrimPrefix(key, lanPrefix)] }
	cfg, err := readLANSettings(read)
	if err != nil || !cfg.service.StrictAuth || len(cfg.service.AllowedDeviceIDs) != 1 || cfg.service.AllowedDeviceIDs[0] != testDevice ||
		cfg.service.SIPListen != "10.254.254.1:15060" || cfg.service.StreamSourceListen != "127.0.0.1:0" || cfg.service.AutoPlayOnRegister {
		t.Fatal("有效配置未能限制监听与单设备注册")
	}
	for _, entry := range [][2]string{
		{"LOCAL_IP", ""}, {"LOCAL_IP", "0.0.0.0"}, {"LOCAL_IP", "127.0.0.1"}, {"LOCAL_IP", "192.0.2.1"},
		{"DEVICE_IP", "camera.invalid"}, {"DEVICE_IP", "::ffff:10.254.254.2"}, {"DEVICE_IP", "10.254.254.1"},
		{"DEVICE_ID", ""}, {"DEVICE_ID", testDevice + "," + testChannel}, {"CHANNEL_ID", "other"},
		{"SERVER_ID", testDevice}, {"REALM", "invalid"}, {"PASSWORD", ""}, {"PASSWORD", "<example>"},
		{"RTP_PORT", "15060"}, {"SIP_PORT", "80"}, {"RTP_PORT", "65536"}, {"MEDIA", "tcp-active"},
		{"TIMEOUT", "0"}, {"TIMEOUT", "1h"},
	} {
		key, value := entry[0], entry[1]
		old := values[key]
		values[key] = value
		_, err := readLANSettings(read)
		if err == nil || strings.Contains(err.Error(), testDevice) || strings.Contains(err.Error(), "synthetic-only") {
			t.Fatalf("非法参数 %s 未被安全拒绝", key)
		}
		values[key] = old
	}
}

func TestLANCatalogProofLoopback(t *testing.T) {
	cam := loopback(t, "udp4")
	cam.register()
	s := cam.svc
	cfg := lanSettings{device: testDevice, camera: netip.MustParseAddr("127.0.0.1")}
	if !lanPeer(s, cfg) || lanPeer(s, lanSettings{device: testDevice, camera: netip.MustParseAddr("127.0.0.2")}) {
		t.Fatal("注册来源检查失败")
	}
	at := s.Devices()[0].RegisteredAt
	check := func(want string, ambiguous bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if !awaitLAN(ctx, func() bool {
			ch, err := lanChannel(s, cfg, at)
			return ch == want && (err != nil) == ambiguous
		}) {
			t.Fatal("未能正确区分占位通道、真实目录与多通道")
		}
	}
	check("", false)
	// The registration placeholder and subsequent catalog must have distinct wall-clock stamps.
	time.Sleep(time.Millisecond)
	cam.message(manscdp.Catalog{CmdType: manscdp.CmdCatalog, SN: 1, DeviceID: testDevice, SumNum: 1,
		Item: []manscdp.Item{{DeviceID: testDevice}}})
	check(testDevice, false)
	cam.message(manscdp.Catalog{CmdType: manscdp.CmdCatalog, SN: 2, DeviceID: testDevice, SumNum: 2,
		Item: []manscdp.Item{{DeviceID: testChannel}, {DeviceID: "34020000001320000003"}}})
	check("", true)
	cfg.channel = testChannel
	check(testChannel, false)
}

// 显式指定本地 FFmpeg 时，用合成 IDR 走一遍实际 SIP、RTP/PS、MPEG-TS 和解码丢弃路径。
func TestLANDecoderLoopback(t *testing.T) {
	bin := os.Getenv(lanPrefix + "FFMPEG")
	if bin == "" || os.Getenv("CAMERA_HUB_GO2RTC_TEST_BIN") == "" {
		t.Skip("未指定本地 FFmpeg 和 go2rtc，跳过合成媒体测试")
	}
	for _, audio := range []bool{false, true} {
		t.Run(map[bool]string{false: "video", true: "video-audio"}[audio], func(t *testing.T) { testLANDecoder(t, bin, audio) })
	}
}
func testLANDecoder(t *testing.T, bin string, withAudio bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if !withAudio {
		empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "video/mp2t")
			w.WriteHeader(http.StatusOK)
		}))
		defer empty.Close()
		if v, a := decodeLANMedia(t, ctx, bin, empty.URL); v != 0 || a != 0 {
			t.Fatal("空流被误判为可播放")
		}
	}
	makeFrame := exec.CommandContext(ctx, bin, "-nostdin", "-v", "quiet", "-f", "lavfi", "-i", "testsrc2=size=160x120:rate=25",
		"-frames:v", "1", "-c:v", "libx264", "-threads", "1", "-g", "1", "-f", "h264", "pipe:1")
	makeFrame.Env = gbMediaTestEnv()
	frame, err := makeFrame.Output()
	if err != nil || len(frame) == 0 {
		t.Fatal("本机合成视频帧失败")
	}
	cam := loopback(t, "udp4")
	cam.register()
	cam.catalog()
	url := make(chan string, 1)
	go func() {
		source, _ := cam.svc.SourceURL(ctx, testChannel)
		url <- source
	}()
	port := cam.answerInvite("video", 0)
	source := <-url
	if source == "" {
		t.Fatal("本机模拟点播未建立")
	}
	dest := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	rtp := psmux.NewRTPPacketizer(udpCameraSocket(t), dest, 1234567890, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		mux := psmux.New()
		mux.SetVideoCodec("h264")
		if withAudio {
			mux.SetAudioCodec("g711a")
		}
		voice := bytes.Repeat([]byte{0xd5}, 320)
		tick := time.NewTicker(40 * time.Millisecond)
		defer tick.Stop()
		for pts := int64(90000); ; pts += 3600 {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				data := mux.WriteAU(frame, pts, true)
				if withAudio {
					data = mux.AppendAudioPES(data, voice, pts)
				}
				if rtp.Send(data, pts) != nil {
					cancel()
					return
				}
			}
		}
	}()
	v, a := decodeLANMedia(t, ctx, bin, source)
	cancel()
	<-done
	if v < 3 || (a > 0) != withAudio {
		t.Fatalf("模拟摄像头解码帧数错误，视频=%d 音频=%d", v, a)
	}
	if err := cam.svc.Stop(); err != nil || cam.svc.sessions.SessionCount() != 0 {
		t.Fatal("模拟会话未释放")
	}
}
