package gb28181

import (
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/mickeyzzc/gb28181-go/psmux"
)

func (c *testCamera) openSource() (string, int) {
	c.t.Helper()
	type result struct {
		url string
		err error
	}
	ready := make(chan result, 1)
	go func() {
		src, err := c.svc.SourceURL(c.t.Context(), testChannel)
		ready <- result{src, err}
	}()
	port := c.answerInvite("video", 0)
	r := <-ready
	if r.err != nil {
		c.t.Fatal(r.err)
	}
	return r.url, port
}

func (c *testCamera) feed() *broadcaster {
	c.t.Helper()
	c.svc.playMu.Lock()
	defer c.svc.playMu.Unlock()
	p := c.svc.plays[testChannel]
	if p == nil || !p.ready {
		c.t.Fatal("媒体源未准备就绪")
	}
	return p.feed
}

func (c *testCamera) waitReaders(want int) time.Time {
	c.t.Helper()
	b := c.feed()
	deadline := time.Now().Add(2 * time.Second)
	for {
		b.mu.Lock()
		n, since := len(b.subscribers), b.idleSince
		b.mu.Unlock()
		if n == want {
			return since
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("HTTP 源读者数为 %d，预期 %d", n, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func (c *testCamera) getStream(url string, status int) *http.Response {
	c.t.Helper()
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(url)
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != status {
		c.t.Fatalf("本地媒体源响应 %d，预期 %d", resp.StatusCode, status)
	}
	return resp
}

func TestReadersShareAndReleaseSIPSession(t *testing.T) {
	cam := loopback(t, "udp4")
	cam.register()
	cam.catalog()
	url, port := cam.openSource()
	if len(cam.reg.ensured) != 0 || cam.svc.streamURL(testChannel) != "" {
		t.Fatal("本机读取不应启动中继")
	}
	cam.reg.failNext = true
	if _, err := cam.svc.Play(t.Context(), testChannel); err == nil || cam.svc.sessions.SessionCount() != 1 {
		t.Fatal("中继失败不应中断原生录像")
	}
	cam.reg.failNext = false
	if _, err := cam.svc.Play(t.Context(), testChannel); err != nil || cam.reg.ensured["gb28181-"+testChannel] != url || cam.svc.sessions.SessionCount() != 1 {
		t.Fatal("追加预览未复用录像会话")
	}
	// go2rtc 可将多个下游复用为一路，也可为预览与另一别名分别读取媒体源。
	first := cam.getStream(url, http.StatusOK)
	second := cam.getStream(url, http.StatusOK)
	cam.waitReaders(2)
	first.Body.Close()
	cam.waitReaders(1)
	cam.svc.reapAt(time.Now().Add(time.Hour))
	if cam.svc.sessions.SessionCount() != 1 || len(cam.reg.deleted) != 0 {
		t.Fatal("关闭一个预览不应中断仍在读取的录像或分析任务")
	}
	dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	rtp := psmux.NewRTPPacketizer(udpCameraSocket(t), dst, 1234567890, 1)
	assertPSMedia(t, rtp, second.Body)
	second.Body.Close()
	idle := cam.waitReaders(0)
	cam.svc.reapAt(idle.Add(mediaIdleGrace - time.Millisecond))
	if cam.svc.sessions.SessionCount() != 1 {
		t.Fatal("未等到重连宽限期结束")
	}

	reconnected := cam.getStream(url, http.StatusOK)
	cam.waitReaders(1)
	cam.svc.reapAt(idle.Add(2 * mediaIdleGrace))
	if cam.svc.sessions.SessionCount() != 1 {
		t.Fatal("宽限期内重连后仍被回收")
	}
	reconnected.Body.Close()
	idle = cam.waitReaders(0)
	// 即使接收器一直有 RTP，状态轮询也不能延长已无消费者的会话。
	_ = cam.svc.Status()
	cam.svc.reapAt(idle.Add(mediaIdleGrace))
	cam.wait("BYE", "")
	if cam.svc.sessions.SessionCount() != 0 || len(cam.reg.deleted) != 1 || cam.svc.streamURL(testChannel) != "" {
		t.Fatal("最后一名读者退出后未清理 SIP 与媒体注册")
	}
	assertReleased(t, "udp4", ":"+strconv.Itoa(port))
	cam.getStream(url, http.StatusNotFound).Body.Close()
	if cam.svc.sessions.SessionCount() != 0 {
		t.Fatal("失效的本机 HTTP 地址不能触发新 INVITE")
	}

	// 通过受控入口重新点流，应能复用唯一 RTP 端口。
	nextURL, nextPort := cam.openSource()
	if nextPort != port || nextURL != url {
		t.Fatal("点流回收后，重新注册的端口或流地址不正确")
	}
}

func TestNoReaderExpiresUnlessPlayRequestedAgain(t *testing.T) {
	cam := loopback(t, "udp4")
	cam.register()
	cam.catalog()
	url, _ := cam.openSource()
	b := cam.feed()
	b.mu.Lock()
	b.idleSince = time.Now().Add(-mediaIdleGrace)
	b.mu.Unlock()
	// 显式点流请求后，go2rtc 的首次 HTTP 连接可能尚未到达。
	if _, err := cam.svc.Play(t.Context(), testChannel); err != nil {
		t.Fatal(err)
	}
	cam.svc.reap()
	if cam.svc.sessions.SessionCount() != 1 {
		t.Fatal("重新点流时没有给读者留出连接时间")
	}
	since := cam.waitReaders(0)
	cam.svc.reapAt(since.Add(mediaIdleGrace))
	cam.wait("BYE", "")
	cam.getStream(url, http.StatusNotFound).Body.Close()
	if cam.svc.sessions.SessionCount() != 0 {
		t.Fatal("从未有读者的点流没有回收")
	}
}

func TestReapUnboundRetry(t *testing.T) {
	cam := loopback(t, "udp4")
	cam.register()
	cam.catalog()
	// 模拟上游看门狗在应用层已卸载播放任务后才发起的延迟重试。
	result := make(chan error, 1)
	go func() { result <- cam.svc.server.InviteChannel(testDevice, testChannel) }()
	cam.answerInvite("video", 0)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	cam.svc.reap()
	cam.wait("BYE", "")
	if cam.svc.sessions.SessionCount() != 0 {
		t.Fatal("上游未绑定的重试会话仍在接收媒体")
	}
}
