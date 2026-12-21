package gb28181

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"github.com/mickeyzzc/gb28181-go/manscdp"
	"github.com/mickeyzzc/gb28181-go/psmux"
)

// 使用本机私有 IPv4 验证 HA host_network 的通配监听场景。所有目标均是
// 本机临时监听器，不发现、不访问局域网设备。
func TestHostNetworkSDPAndShutdown(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip("无法枚举本机网卡")
	}
	var ip net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			ip = n.IP.To4()
			break
		}
	}
	if ip == nil {
		t.Skip("没有本机私有 IPv4 网卡")
	}
	cam := localCamera(t, "udp4", ip.String(), "udp")
	cam.register()
	cam.catalog()
	ctx := control.WithHumanSession(t.Context(), "operator", model.RoleAdmin)
	results := make(chan error, 1)
	go func() { _, err := cam.svc.Play(ctx, testChannel); results <- err }()
	rtpPort := cam.answerInvite("video", 0)
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	audio, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		t.Fatal("无法绑定模拟对讲端口")
	}
	defer audio.Close()
	video, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		t.Fatal("无法绑定模拟视频端口")
	}
	defer video.Close()
	rtp := psmux.NewRTPPacketizer(video, &net.UDPAddr{IP: ip, Port: rtpPort}, 1234567890, 1)
	assertSourceMedia(t, cam, rtp)

	if err := cam.svc.PTZ(ctx, testChannel, model.PTZCommand{Direction: model.PTZStop}); err != nil {
		t.Fatal(err)
	}
	ptz := cam.wait("MESSAGE", "A50F0100000000")
	if !strings.Contains(ptz.Contact, "@"+cam.conn.RemoteAddr().String()) {
		t.Fatal("云台指令未使用可达信令地址")
	}
	go func() { results <- cam.svc.Talk(ctx, testChannel, true) }()
	talkPort := cam.answerInvite("audio", audio.LocalAddr().(*net.UDPAddr).Port)
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	voice := bytes.Repeat([]byte{0xd5}, 160)
	if err := cam.svc.WriteTalkAudio(ctx, testChannel, voice); err != nil {
		t.Fatal(err)
	}
	pkt := make([]byte, 1024)
	audio.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, peer, err := audio.ReadFromUDP(pkt)
	if err != nil || !peer.IP.Equal(ip) || peer.Port != talkPort || n != 12+len(voice) || !bytes.Equal(pkt[12:n], voice) {
		t.Fatal("模拟对讲接收端未收到来自 SDP 声明地址的 PCMA")
	}
	sourceAddr := cam.svc.source.addr
	if err := cam.svc.Stop(); err != nil {
		t.Fatal(err)
	}
	if cam.svc.Status().Running || cam.svc.sessions.SessionCount() != 0 || len(cam.reg.deleted) != 1 {
		t.Fatal("关停后仍有活动会话")
	}
	assertReleased(t, "tcp4", sourceAddr)
	assertReleased(t, "udp4", cam.svc.cfg.SIPListen)
	assertReleased(t, "tcp4", cam.svc.cfg.SIPListen)
	assertReleased(t, "udp4", ":"+strconv.Itoa(rtpPort))
	assertReleased(t, "udp4", ":"+strconv.Itoa(talkPort))
}

func TestLoopbackTCPMedia(t *testing.T) {
	for _, media := range []string{"tcp-active", "tcp-passive"} {
		t.Run(media, func(t *testing.T) {
			cam := localCamera(t, "tcp4", "127.0.0.1", media)
			cam.register()
			cam.catalog()
			var listener *net.TCPListener
			answerPort := 0
			if media == "tcp-active" {
				var err error
				listener, err = net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
				answerPort = listener.Addr().(*net.TCPAddr).Port
			}
			results := make(chan error, 1)
			go func() { _, err := cam.svc.Play(t.Context(), testChannel); results <- err }()
			port := cam.answerInvite("video", answerPort)
			if err := <-results; err != nil {
				t.Fatal(err)
			}
			var conn net.Conn
			var err error
			if listener != nil {
				if port != 9 {
					t.Fatal("主动模式 SDP 应使用 discard 端口")
				}
				listener.SetDeadline(time.Now().Add(2 * time.Second))
				conn, err = listener.Accept()
			} else {
				conn, err = net.DialTimeout("tcp4", "127.0.0.1:"+strconv.Itoa(port), 2*time.Second)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			assertSourceMedia(t, cam, psmux.NewRTPPacketizerTCP(conn, 1234567890, 1))
		})
	}
}

func assertSourceMedia(t *testing.T, cam *testCamera, rtp *psmux.RTPPacketizer) {
	t.Helper()
	url, err := cam.svc.SourceURL(t.Context(), testChannel)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 4 * time.Second}).Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	assertPSMedia(t, rtp, resp.Body)
}

func assertReleased(t *testing.T, network, addr string) {
	t.Helper()
	if network == "udp4" {
		c, err := net.ListenPacket(network, addr)
		if err != nil {
			t.Fatal("UDP 监听未释放")
		}
		c.Close()
		return
	}
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal("TCP 监听未释放")
	}
	l.Close()
}

func TestSIPPortCollision(t *testing.T) {
	for _, block := range []string{"tcp4", "udp4"} {
		t.Run(block, func(t *testing.T) {
			cfg := validTestConfig()
			cfg.SIPListen = signalAddr(t)
			cfg.StreamSourceListen = signalAddr(t)
			for cfg.StreamSourceListen == cfg.SIPListen {
				cfg.StreamSourceListen = signalAddr(t)
			}
			if block == "tcp4" {
				l, err := net.Listen(block, cfg.SIPListen)
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
			} else {
				c, err := net.ListenPacket(block, cfg.SIPListen)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
			}
			svc, err := NewService(cfg, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Stop()
			if err := svc.Start(t.Context()); err == nil || svc.Status().Running || strings.Contains(svc.Status().LastError, cfg.SIPListen) {
				t.Fatal("端口冲突时应拒绝启动并仅返回脱敏原因")
			}
			assertReleased(t, "tcp4", cfg.StreamSourceListen)
			if block == "tcp4" {
				assertReleased(t, "udp4", cfg.SIPListen)
			} else {
				assertReleased(t, "tcp4", cfg.SIPListen)
			}
		})
	}
}

func TestCancelReleasesListenersAndPermitsRestart(t *testing.T) {
	cfg := validTestConfig()
	cfg.SIPListen = signalAddr(t)
	cfg.StreamSourceListen = "127.0.0.1:0"
	svc, err := NewService(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Stop()
	for range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		if err := svc.Start(ctx); err != nil {
			cancel()
			t.Fatal(err)
		}
		sourceAddr := svc.source.addr
		cancel()
		deadline := time.Now().Add(3 * time.Second)
		for svc.snapshotRunning() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if svc.snapshotRunning() {
			t.Fatal("调用方取消后，服务仍在运行")
		}
		// 等待异步关闭完成，Stop 也必须支持幂等调用。
		if err := svc.Stop(); err != nil {
			t.Fatal(err)
		}
		assertReleased(t, "tcp4", sourceAddr)
		assertReleased(t, "udp4", cfg.SIPListen)
		assertReleased(t, "tcp4", cfg.SIPListen)
	}
}

type logCapture struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (l *logCapture) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(b)
}

func TestPrivateSIPLogs(t *testing.T) {
	prev, writer, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	capture := &logCapture{}
	slog.SetDefault(slog.New(slog.NewTextHandler(capture, &slog.HandlerOptions{Level: slog.LevelDebug})))
	cam := loopback(t, "udp4")
	cam.register()
	cam.catalog()
	cam.message(manscdp.DeviceInfo{CmdType: manscdp.CmdDeviceInfo, SN: 2, DeviceID: testDevice, DeviceName: "test-private-label"})
	cam.message(manscdp.Alarm{CmdType: manscdp.CmdAlarm, DeviceID: testChannel, SN: 3, AlarmDescription: "test-private-event"})
	if err := cam.svc.Stop(); err != nil {
		t.Fatal(err)
	}
	filterProtocolLogs()
	slog.With("component", "gb28181_sip").Debug("Authorization: Digest test-auth-data")
	slog.With("component", "gb28181-platform").Warn("test-private-event")
	slog.With("component", "application").Info("normal-app-log")
	log.Print("normal-plain-log")
	capture.mu.Lock()
	defer capture.mu.Unlock()
	got := capture.out.String()
	if !strings.Contains(got, "normal-app-log") || !strings.Contains(got, "normal-plain-log") {
		t.Fatal("日志过滤器不应屏蔽正常应用日志")
	}
	for _, private := range []string{testDevice, testChannel, cam.svc.cfg.Password, "test-private-", "127.0.0.1", "REGISTER", "Authorization", "test-auth-data"} {
		if strings.Contains(got, private) {
			t.Fatal("调试日志中出现协议报文或设备资料")
		}
	}
}
