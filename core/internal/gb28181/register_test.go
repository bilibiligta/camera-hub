package gb28181

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	"github.com/mickeyzzc/gb28181-go/device"
	"github.com/mickeyzzc/gb28181-go/manscdp"
	"github.com/mickeyzzc/gb28181-go/psmux"
)

const (
	testDevice  = "34020000001320000001"
	testChannel = "34020000001320000002"
)

// Windows 上 TCP 和 UDP 分别保留成段的端口，随机选择两种协议均可用的本机端口。
func signalAddr(t *testing.T) string {
	t.Helper()
	for range 64 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(20000+rand.IntN(26000)))
		u, err := net.ListenPacket("udp4", addr)
		if err != nil {
			continue
		}
		l, err := net.Listen("tcp4", addr)
		u.Close()
		if err == nil {
			l.Close()
			return addr
		}
	}
	t.Fatal("无可用的 SIP 测试端口")
	return ""
}

type testCamera struct {
	t    *testing.T
	svc  *Service
	conn net.Conn
	r    *bufio.Reader
	seq  int
	sink *fakeSink
	reg  *fakeRegistrar
}

func udpCameraSocket(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func loopback(t *testing.T, transport string) *testCamera {
	t.Helper()
	return localCamera(t, transport, "127.0.0.1", "udp")
}

func localCamera(t *testing.T, transport, host, media string) *testCamera {
	t.Helper()
	cfg := validTestConfig()
	cfg.SIPListen = signalAddr(t)
	_, sipPort, _ := net.SplitHostPort(cfg.SIPListen)
	if host != "127.0.0.1" {
		cfg.SIPListen = ":" + sipPort
	}
	cfg.MediaTransport = media
	cfg.StreamSourceListen = "127.0.0.1:0"
	cfg.AllowedDeviceIDs = []string{testDevice}
	for {
		_, cfg.PortRange, _ = net.SplitHostPort(signalAddr(t))
		if cfg.PortRange != sipPort {
			break
		}
	}
	cam := &testCamera{t: t, sink: &fakeSink{events: make(chan model.Event, 2)}, reg: newFakeRegistrar()}
	var err error
	cam.svc, err = NewService(cfg, cam.reg, cam.sink)
	if err != nil {
		t.Fatal(err)
	}
	if err = cam.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cam.svc.Stop()
		if cam.conn != nil {
			cam.conn.Close()
		}
	})
	cam.conn, err = net.DialTimeout(transport, net.JoinHostPort(host, sipPort), 2*time.Second)
	if err != nil {
		t.Fatal("无法建立本机模拟摄像机连接")
	}
	if transport == "tcp4" {
		cam.r = bufio.NewReader(cam.conn)
	}
	return cam
}

func (c *testCamera) request(method string) device.SipMessage {
	c.seq++
	cfg := c.svc.cfg
	uri := "sip:" + cfg.ServerID + "@" + cfg.Realm
	from := "<sip:" + testDevice + "@" + cfg.Realm + ">"
	addr := c.conn.LocalAddr().String()
	proto := "UDP"
	if c.r != nil {
		proto = "TCP"
	}
	msg := device.SipMessage{
		Method: method, RequestURI: uri, From: from + ";tag=localtest", To: "<" + uri + ">",
		CallID: fmt.Sprintf("cam-%d@localhost", c.seq), CSeq: fmt.Sprintf("%d %s", c.seq, method),
		Contact: "<sip:" + testDevice + "@" + addr + ">", MaxForwards: "70",
		Via: fmt.Sprintf("SIP/2.0/%s %s;branch=z9hG4bK-test%d;rport", proto, addr, c.seq),
	}
	if method == "REGISTER" {
		msg.To = from
		msg.Expires = "3600"
		msg.CallID = "register@localhost"
	}
	return msg
}

func (c *testCamera) send(m device.SipMessage) {
	c.t.Helper()
	if _, err := c.conn.Write(m.Serialize()); err != nil {
		c.t.Fatal(err)
	}
}

func (c *testCamera) next() device.SipMessage {
	c.t.Helper()
	var data []byte
	if c.r == nil {
		buf := make([]byte, 8192)
		n, err := c.conn.Read(buf)
		if err != nil {
			c.t.Fatal(err)
		}
		data = buf[:n]
	} else {
		for {
			line, err := c.r.ReadString('\n')
			if err != nil {
				c.t.Fatal(err)
			}
			data = append(data, line...)
			if line == "\r\n" {
				break
			}
		}
		head, err := device.Parse(data)
		if err != nil {
			c.t.Fatal(err)
		}
		payload := make([]byte, head.ContentLength)
		if _, err = io.ReadFull(c.r, payload); err != nil {
			c.t.Fatal(err)
		}
		data = append(data, payload...)
	}
	msg, err := device.Parse(data)
	if err != nil {
		c.t.Fatal(err)
	}
	return msg
}

// 自动确认平台启动时的设备信息、状态、目录查询和订阅，等待指定报文。
func (c *testCamera) wait(method, contains string) device.SipMessage {
	c.t.Helper()
	c.conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	for {
		msg := c.next()
		if msg.Method != "" && msg.Method != "ACK" && msg.Method != "INVITE" {
			c.send(device.Build200OK(msg, "", ""))
		}
		if method == msg.Method && strings.Contains(msg.Body, contains) {
			return msg
		}
	}
}

func (c *testCamera) register() {
	c.t.Helper()
	c.registerWithOnlineCount(0)
}

func (c *testCamera) registerWithOnlineCount(existing int) {
	c.t.Helper()
	c.send(c.request("REGISTER"))
	res := c.wait("", "")
	challenge, err := device.ParseChallenge(res.WWWAuthenticate)
	if err != nil || res.StatusCode != 401 || len(c.svc.Devices()) != existing {
		c.t.Fatal("未认证时应返回 Digest 挑战，设备列表不能变化")
	}
	req := c.request("REGISTER")
	req.Authorization = device.BuildAuthorizationHeader(challenge, testDevice, c.svc.cfg.Password, req.RequestURI, "REGISTER")
	c.send(req)
	if res = c.wait("", ""); res.StatusCode != 200 || c.svc.Status().OnlineCount != 1 {
		c.t.Fatalf("注册失败 %d", res.StatusCode)
	}
	c.wait("MESSAGE", "<CmdType>Catalog</CmdType>")
}

func (c *testCamera) message(payload any) {
	c.t.Helper()
	body, err := manscdp.Encode(payload)
	if err != nil {
		c.t.Fatal(err)
	}
	msg := c.request("MESSAGE")
	msg.Body = string(body)
	msg.ContentType = "Application/MANSCDP+xml"
	c.send(msg)
	if res := c.wait("", ""); res.StatusCode != 200 {
		c.t.Fatalf("设备消息未被接受 %d", res.StatusCode)
	}
}

func (c *testCamera) catalog() {
	c.message(manscdp.Catalog{CmdType: manscdp.CmdCatalog, SN: 1, DeviceID: testDevice, SumNum: 1, Item: []manscdp.Item{{DeviceID: testChannel, Name: "Camera"}}})
}

func TestLoopbackRegisterChallenge(t *testing.T) {
	for _, transport := range []string{"udp4", "tcp4"} {
		t.Run(transport, func(t *testing.T) {
			cam := loopback(t, transport)
			cam.register()
			cam.catalog()
			cam.message(manscdp.DeviceInfo{CmdType: manscdp.CmdDeviceInfo, SN: 2, DeviceID: testDevice, Manufacturer: "Mock", Model: "Model", DeviceName: "Unit"})
			cam.message(manscdp.Keepalive{CmdType: manscdp.CmdKeepalive, SN: 3, DeviceID: testDevice, Status: "OK"})
			d := cam.svc.Devices()[0]
			if d.RegisteredAt.IsZero() || d.LastKeepalive.Before(d.RegisteredAt) || d.Name != "Unit" || d.Manufacturer != "Mock" || d.Model != "Model" || len(d.Channels) != 1 || d.Channels[0].ID != testChannel {
				t.Fatal("目录或心跳元数据不正确")
			}
			cam.message(manscdp.Alarm{CmdType: manscdp.CmdAlarm, DeviceID: testChannel, SN: 4, AlarmMethod: "2", AlarmDescription: "Motion"})
			select {
			case e := <-cam.sink.events:
				if e.Type != model.EventGB28181Alarm || e.Data["channel_id"] != testChannel || e.Data["message"] != "Motion" {
					t.Fatal("告警内容不正确")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("未收到告警")
			}
			if cam.svc.sessions.SessionCount() != 0 {
				t.Fatal("告警不应触发点流")
			}
		})
	}
}

func TestGBVideoAlarmLoopback(t *testing.T) {
	for _, transport := range []string{"udp4", "tcp4"} {
		t.Run(transport, func(t *testing.T) {
			cam := loopback(t, transport)
			cam.register()
			cam.catalog()
			for i, tc := range []struct {
				method, kind, param, extra, description string
				want                                    model.EventType
			}{
				{"5", "2", "", "", "Motion", model.EventMotion},
				{"5", "5", "", "", "", model.EventLineCross},
				{"5", "6", "1", "", "", model.EventAreaIntrusion},
				{"5", "6", "", "", "", model.EventAreaIntrusion},
				{"5", "8", "", "", "", model.EventLoiter},
				{"5", "13", "", "", "", model.EventVideoTamper},
				{"5", "6", "2", "", "", ""},
				{"5", "6", "9", "", "", ""},
				{"5", "2", "2", "", "", ""},
				{"2", "2", "", "", "Motion", ""},
				{"6", "2", "", "", "Motion", ""},
				{"25", "2", "", "", "Motion", ""},
				{"5", "11", "", "", "Tamper", ""},
				{"5", "2", "", "<AlarmType>5</AlarmType>", "", ""},
				{"5", "2", "", "<AlarmStatus>0</AlarmStatus>", "", ""},
				{"5", "2", "", "", "Motion cleared", ""},
				{"5", "2", "", "", "报警恢复", ""},
				{"5", "2", "", "", "Office weekend motion", model.EventMotion},
				{"5", "2", "", "", "北门_Office_移动侦测", model.EventMotion},
				{"5", "2", "", "", "Motion_Alarm_OFF", ""},
				{"5", "2", "", "", "MotionDetectionEnded", ""},
				{"5", "2", "", "", "alarmRestored", ""},
				{"5", "2", "", "", "移动侦测CLEAR", ""},
				{"5", "2", "", "", "Motion-报警解除", ""},
				{"5", "2", "", "", "EVENT_CANCELLED", ""},
				{"5", "2", "", "", "MotionAlarmStop", ""},
				{"5", "2", "", "", "AlarmEndEvent", ""},
				{"5", "2", "", "", "Device_offline", ""},
				{"5", "2", "", "", "ALARM_RECOVERED", ""},
				{"5", "99", "", "", "Office motion", ""},
				{"5", "2", "", "<Info><AlarmType>2</AlarmType></Info>", "", ""},
			} {
				param := ""
				if tc.param != "" {
					param = "<AlarmTypeParam><EventType>" + tc.param + "</EventType></AlarmTypeParam>"
				}
				method := []string{"MESSAGE", "NOTIFY"}[i%2]
				msg := cam.request(method)
				msg.ContentType = "Application/MANSCDP+xml"
				msg.Body = fmt.Sprintf(`<Notify><CmdType>Alarm</CmdType><SN>%d</SN><DeviceID>%s</DeviceID><AlarmPriority>2</AlarmPriority><AlarmMethod>%s</AlarmMethod><AlarmTime>2026-12-26T12:00:00</AlarmTime><AlarmDescription>%s</AlarmDescription><Info><AlarmType>%s</AlarmType>%s</Info>%s</Notify>`, i+5, testChannel, tc.method, tc.description, tc.kind, param, tc.extra)
				cam.send(msg)
				if res := cam.wait("", ""); res.StatusCode != 200 {
					t.Fatalf("alarm %d rejected (%d)", i, res.StatusCode)
				}
				select {
				case e := <-cam.sink.events:
					got, present := e.Data["native_type"].(string)
					if e.Type != model.EventGB28181Alarm || e.Data["channel_id"] != testChannel || e.Data["source"] != "gb28181" || got != string(tc.want) || present != (tc.want != "") || (present && e.Data["type"] != tc.kind) {
						t.Errorf("alarm %d: expected category %q, got %q", i, tc.want, got)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("alarm %d not received", i)
				}
			}
			if cam.svc.sessions.SessionCount() != 0 {
				t.Fatal("classifying an alarm opened media")
			}
		})
	}
}

func (c *testCamera) answerInvite(kind string, answerPort int) int {
	c.t.Helper()
	invite := c.wait("INVITE", "m="+kind+" ")
	_, field, ok := strings.Cut(invite.Body, "m="+kind+" ")
	if !ok || !strings.Contains(invite.RequestURI, testChannel) {
		c.t.Fatal("INVITE 目标通道或媒体类型错误")
	}
	server := c.conn.RemoteAddr().String()
	host, _, _ := net.SplitHostPort(server)
	if !strings.Contains(invite.Contact, "@"+server) || !strings.Contains(invite.Body, " 0 0 IN IP4 "+host+"\r\n") ||
		!strings.Contains(invite.Body, "c=IN IP4 "+host+"\r\n") {
		c.t.Fatal("INVITE 未使用摄像机可达的本机地址或正确的信令端口")
	}
	port, err := strconv.Atoi(strings.Fields(field)[0])
	if err != nil {
		c.t.Fatal(err)
	}
	body := invite.Body
	if strings.Contains(body, "a=setup:active") {
		body = strings.Replace(body, "a=setup:active", "a=setup:passive", 1)
	} else {
		body = strings.Replace(body, "a=setup:passive", "a=setup:active", 1)
	}
	body = strings.Replace(body, "a=recvonly", "a=sendonly", 1)
	if answerPort != 0 {
		body = strings.Replace(body, fmt.Sprintf("m=%s %d ", kind, port), fmt.Sprintf("m=%s %d ", kind, answerPort), 1)
	}
	reply := device.Build200OK(invite, "application/sdp", body)
	reply.Contact = "<sip:" + testChannel + "@" + c.conn.LocalAddr().String() + ">"
	c.send(reply)
	ack := c.wait("ACK", "")
	if kind == "audio" && (!strings.Contains(invite.From, ";tag=") || ack.From != invite.From) {
		c.t.Fatal("talk ACK must preserve the INVITE From tag")
	}
	return port
}

func TestLoopbackRTPAndRetry(t *testing.T) {
	cam := loopback(t, "udp4")
	cam.register()
	cam.catalog()
	ctx := t.Context()
	results := make(chan error, 1)
	play := func() { _, err := cam.svc.Play(ctx, testChannel); results <- err }
	// go2rtc 注册失败也必须回收 SIP 会话和唯一的 RTP 端口，以便马上重试。
	cam.reg.failNext = true
	go play()
	cam.answerInvite("video", 0)
	if err := <-results; err == nil || cam.svc.sessions.SessionCount() != 0 {
		t.Fatal("注册失败时会话没有回收")
	}
	cam.wait("BYE", "")
	cam.reg.failNext = false
	go play()
	port := cam.answerInvite("video", 0)
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	if cam.svc.Devices()[0].Channels[0].Status != "playing" {
		t.Fatal("通道应处于播放状态")
	}
	url, err := cam.svc.SourceURL(ctx, testChannel)
	if err != nil || cam.reg.ensured["gb28181-"+testChannel] != url {
		t.Fatal("未注册正确的媒体源")
	}
	client := http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	rtp := psmux.NewRTPPacketizer(udpCameraSocket(t), dst, 1234567890, 1)
	assertPSMedia(t, rtp, resp.Body)
	cam.message(manscdp.Keepalive{CmdType: manscdp.CmdKeepalive, SN: 5, DeviceID: testDevice, Status: "OFF"})
	cam.svc.reap()
	if cam.svc.Status().OnlineCount != 0 || cam.svc.sessions.SessionCount() != 0 || len(cam.reg.deleted) != 1 {
		t.Fatal("设备离线后没有回收媒体会话")
	}
}

func assertPSMedia(t *testing.T, rtp *psmux.RTPPacketizer, stream io.Reader) {
	t.Helper()
	mux := psmux.New()
	mux.SetVideoCodec("h264")
	mux.SetAudioCodec("g711a")
	au := annexB([][]byte{{0x67, 0x64, 0, 0x1f}, {0x68, 0xce, 0x06}, {0x65, 0x88, 0x42}})
	voice := bytes.Repeat([]byte{0xd5}, 160)
	for i := range 10 {
		pts := int64(90000 + i*3600)
		ps := mux.WriteAU(au, pts, true)
		ps = mux.AppendAudioPES(ps, voice, pts)
		if err := rtp.Send(ps, pts); err != nil {
			t.Fatal(err)
		}
	}
	got := make([]byte, tsSize*4)
	if _, err := io.ReadFull(stream, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, au) || !bytes.Contains(got, voice) {
		t.Fatal("RTP/PS 音视频没有转发到本地媒体源")
	}
}

func TestLoopbackManualPTZAndTalk(t *testing.T) {
	cam := loopback(t, "udp4")
	cam.register()
	cam.catalog()
	svc := cam.svc
	move := model.PTZCommand{Direction: model.PTZLeft, Speed: 0.5}
	voice := bytes.Repeat([]byte{0xd5}, 160)
	ctx := context.Background()
	if !errors.Is(svc.PTZ(ctx, testChannel, move), model.ErrUnauthorized) || !errors.Is(svc.Talk(ctx, testChannel, true), model.ErrUnauthorized) || !errors.Is(svc.WriteTalkAudio(ctx, testChannel, voice), model.ErrUnauthorized) {
		t.Fatal("拒绝非人工的控制请求")
	}
	admin := control.WithHumanSession(ctx, "operator", model.RoleAdmin)
	if err := svc.PTZ(admin, testChannel, move); err != nil {
		t.Fatal(err)
	}
	cmd := cam.wait("MESSAGE", "<PTZCmd>")
	if !strings.Contains(cmd.Body, "A50F0102800000") || !strings.Contains(cmd.Body, testChannel) {
		t.Fatal("PTZ 指令错误")
	}
	if err := svc.PTZ(ctx, testChannel, model.PTZCommand{Direction: model.PTZStop}); err != nil {
		t.Fatal(err)
	}
	cam.wait("MESSAGE", "A50F0100000000")
	audio := udpCameraSocket(t)
	started := make(chan error, 1)
	go func() { started <- svc.Talk(admin, testChannel, true) }()
	cam.answerInvite("audio", audio.LocalAddr().(*net.UDPAddr).Port)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if err := svc.WriteTalkAudio(admin, testChannel, voice); err != nil {
		t.Fatal(err)
	}
	pkt := make([]byte, 1024)
	audio.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := audio.Read(pkt)
	if err != nil || n != 12+len(voice) || pkt[1]&127 != 8 || !bytes.Equal(pkt[12:n], voice) {
		t.Fatalf("未收到 PCMA 对讲帧 %v", err)
	}
	if err := svc.Talk(ctx, testChannel, false); err != nil {
		t.Fatal(err)
	}
	cam.wait("BYE", "")
	if !errors.Is(svc.WriteTalkAudio(admin, testChannel, voice), model.ErrConflict) {
		t.Fatal("已挂断的对讲仍接受音频")
	}
}

func TestBroadcastRejectsIncompatibleInvite(t *testing.T) {
	cam := loopback(t, "udp4")
	cam.register()
	cam.catalog()
	ctx := control.WithHumanSession(t.Context(), "operator", model.RoleAdmin)
	ctx = context.WithValue(ctx, model.TalkModeKey{}, model.TalkAuto)
	started := make(chan error, 1)
	go func() { started <- cam.svc.Talk(ctx, testChannel, true) }()
	cam.send(device.Build200OK(cam.broadcastMessage(), "", ""))
	invite := cam.request("INVITE")
	invite.ContentType = "application/sdp"
	invite.Body = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 9000 RTP/AVP 96\r\na=rtpmap:96 opus/48000/2\r\na=recvonly\r\n"
	cam.send(invite)
	if res := cam.wait("", ""); res.StatusCode != 488 {
		t.Fatalf("expected incompatible INVITE rejection, got %d", res.StatusCode)
	}
	select {
	case err := <-started:
		if err == nil || !strings.Contains(err.Error(), "INVITE") || !strings.Contains(err.Error(), "PCMA") {
			t.Fatal("incompatible offer not reported at INVITE stage")
		}
	case <-time.After(time.Second):
		t.Fatal("incompatible INVITE mistaken for missing INVITE")
	}
}

func TestScheduledGBBroadcastLoopback(t *testing.T) {
	for _, stop := range []string{"cancel", "safety"} {
		t.Run(stop, func(t *testing.T) {
			cam := loopback(t, "udp4")
			cam.register()
			cam.catalog()
			audio := udpCameraSocket(t)
			cfg := model.DeviceConfig{ID: "scheduled", Protocol: model.ProtocolGB28181, Enabled: true, GB28181Channel: testChannel, Capabilities: model.Capabilities{Talk: true}}
			adapter := protocol.NewGB28181Adapter(cfg, nil, nil)
			defer adapter.Close()
			adapter.SetPlatform(cam.svc)
			safety := control.NewSafetyState()
			c := control.NewTalkController(map[string]protocol.Adapter{cfg.ID: adapter, "same-channel": adapter}, safety, model.SafetyConfig{}, nil)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			plain := context.WithValue(ctx, model.TalkModeKey{}, model.TalkBroadcast)
			if !errors.Is(adapter.Talk(plain, true), model.ErrUnauthorized) {
				t.Fatal("broadcast mode alone must not grant authority")
			}
			var talk *control.ScheduledTalk
			started := make(chan error, 1)
			go func() {
				var err error
				talk, err = c.StartScheduled(ctx, cfg.ID, "broadcast-task:loopback")
				started <- err
			}()
			cam.send(device.Build200OK(cam.broadcastMessage(), "", ""))
			invite := cam.request("INVITE")
			invite.ContentType = "application/sdp"
			invite.Body = fmt.Sprintf("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP 8\r\na=recvonly\r\n", audio.LocalAddr().(*net.UDPAddr).Port)
			cam.send(invite)
			answer := cam.wait("", "m=audio")
			ack := cam.request("ACK")
			ack.CallID, ack.To, ack.RequestURI = invite.CallID, answer.To, invite.RequestURI
			ack.CSeq = strings.Replace(invite.CSeq, "INVITE", "ACK", 1)
			cam.send(ack)
			if err := <-started; err != nil {
				t.Fatal("scheduled handshake rejected")
			}
			defer c.StopScheduled(talk)
			if _, err := c.StartScheduled(ctx, "same-channel", "broadcast-task:second"); !errors.Is(err, model.ErrConflict) {
				t.Fatal("second alias took over a busy channel")
			}
			frame := bytes.Repeat([]byte{0x2a}, 160)
			if !errors.Is(adapter.WriteTalkAudio(plain, frame), model.ErrUnauthorized) {
				t.Fatal("unauthenticated audio accepted")
			}
			if err := c.WriteScheduled(ctx, talk, frame); err != nil {
				t.Fatal("scheduled audio rejected")
			}
			audio.SetReadDeadline(time.Now().Add(time.Second))
			pkt := make([]byte, 512)
			n, err := audio.Read(pkt)
			if err != nil || n != 172 || pkt[1]&127 != 8 || !bytes.Equal(pkt[12:n], frame) {
				t.Fatal("missing scheduled RTP/PCMA")
			}
			want := error(context.Canceled)
			if stop == "cancel" {
				cancel()
			} else {
				safety.StopAll()
				c.ForceStopAll()
				want = model.ErrDisabled
			}
			if !errors.Is(c.WriteScheduled(t.Context(), talk, frame), want) {
				t.Fatal("stopped task accepted audio")
			}
			c.StopScheduled(talk)
			cam.wait("BYE", "")
			cam.svc.talkMu.Lock()
			defer cam.svc.talkMu.Unlock()
			if len(cam.svc.broadcasts)+len(cam.svc.talks)+len(cam.svc.pendingVoice) != 0 {
				t.Fatal("scheduled channel retained")
			}
		})
	}
}

func TestBroadcastTalkLoopback(t *testing.T) {
	for _, mode := range []string{model.TalkBroadcast, model.TalkAuto} {
		for _, transport := range []string{"udp4", "tcp4"} {
			t.Run(mode+"/"+transport, func(t *testing.T) { broadcastLoopback(t, mode, transport, "local") })
		}
	}
}

func checkBroadcastDiagnostic(t *testing.T, code int, level string) {
	t.Helper()
	status := fmt.Sprintf("SIP %d", code)
	found := false
	for _, e := range diagnostics.Recent() {
		if e.Area != "gb28181" || (!strings.Contains(e.Error, "广播") && !strings.Contains(e.Error, "MESSAGE")) {
			continue
		}
		for _, private := range []string{testDevice, testChannel, "127.0.0.1", "<Notify", "private-marker", "Authorization"} {
			if strings.Contains(e.Error, private) {
				t.Error("broadcast diagnostic contains private data")
			}
		}
		if strings.Contains(e.Error, "MESSAGE") && strings.Contains(e.Error, status) && e.Level == level {
			found = true
		}
	}
	if !found {
		t.Errorf("missing broadcast MESSAGE diagnostic for SIP %d", code)
	}
}

// Leave the broadcast MESSAGE unanswered so each test controls the transaction.
func (c *testCamera) broadcastMessage() device.SipMessage {
	c.t.Helper()
	c.conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	for {
		msg := c.next()
		if msg.Method == "MESSAGE" && strings.Contains(msg.Body, "<CmdType>Broadcast</CmdType>") {
			if !strings.EqualFold(msg.ContentType, "Application/MANSCDP+xml") || msg.ContentLength != len(msg.Body) ||
				msg.CallID == "" || !strings.Contains(msg.From, ";tag=") || !strings.HasSuffix(msg.CSeq, " MESSAGE") {
				c.t.Fatal("invalid broadcast MESSAGE headers")
			}
			cmd, data, err := manscdp.Decode([]byte(msg.Body))
			notify, ok := data.(manscdp.Broadcast)
			if err != nil || cmd != manscdp.CmdBroadcast || !ok || notify.SN <= 0 ||
				notify.SourceID != c.svc.cfg.ServerID || notify.TargetID != testDevice {
				c.t.Fatal("invalid broadcast notification")
			}
			return msg
		}
		if msg.Method == "MESSAGE" || msg.Method == "SUBSCRIBE" {
			c.send(device.Build200OK(msg, "", ""))
		}
	}
}

func TestBroadcastMessageRejection(t *testing.T) {
	for _, tc := range []struct {
		transport string
		code      int
	}{{"udp4", 400}, {"tcp4", 503}} {
		t.Run(strconv.Itoa(tc.code), func(t *testing.T) {
			cam := loopback(t, tc.transport)
			cam.register()
			cam.catalog()
			diagnostics.Clear()
			ctx := control.WithHumanSession(t.Context(), "operator", model.RoleAdmin)
			ctx = context.WithValue(ctx, model.TalkModeKey{}, model.TalkBroadcast)
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			started := make(chan error, 1)
			go func() { started <- cam.svc.Talk(ctx, testChannel, true) }()
			resp := device.Build200OK(cam.broadcastMessage(), "", "")
			resp.StatusCode = 100
			cam.send(resp)
			resp.StatusCode = tc.code
			resp.Body = "<Notify>private-marker</Notify>"
			resp.Headers["X-Diagnostic"] = "private-marker"
			cam.send(resp)
			select {
			case err := <-started:
				if err == nil || !strings.Contains(err.Error(), "MESSAGE") ||
					!strings.Contains(err.Error(), fmt.Sprintf("SIP %d", tc.code)) || strings.Contains(err.Error(), "private-marker") {
					t.Error("missing or unsafe broadcast MESSAGE rejection")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("rejected MESSAGE still waiting for audio INVITE")
			}
			checkBroadcastDiagnostic(t, tc.code, "error")
			cam.svc.talkMu.Lock()
			defer cam.svc.talkMu.Unlock()
			if len(cam.svc.pendingVoice)+len(cam.svc.broadcasts)+len(cam.svc.talks) != 0 {
				t.Error("rejected broadcast left voice state")
			}
		})
	}
}

func TestBroadcastInviteCanProceedWithoutMessageResponse(t *testing.T) {
	cam := loopback(t, "udp4")
	cam.register()
	cam.catalog()
	diagnostics.Clear()

	audio := udpCameraSocket(t)
	ctx := control.WithHumanSession(t.Context(), "operator", model.RoleAdmin)
	ctx = context.WithValue(ctx, model.TalkModeKey{}, model.TalkBroadcast)
	started := make(chan error, 1)
	go func() { started <- cam.svc.Talk(ctx, testChannel, true) }()
	message := cam.broadcastMessage()

	invite := cam.request("INVITE")
	invite.RequestURI = "sip:" + cam.svc.cfg.ServerID + "@" + cam.conn.RemoteAddr().String()
	invite.ContentType = "application/sdp"
	invite.Body = fmt.Sprintf("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP 8\r\na=recvonly\r\n", audio.LocalAddr().(*net.UDPAddr).Port)
	cam.send(invite)

	select {
	case err := <-started:
		if err != nil {
			t.Fatal("audio invite should establish broadcast without MESSAGE response")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("audio invite was blocked by missing MESSAGE response")
	}
	found := false
	for _, e := range diagnostics.Recent() {
		if e.Area == "gb28181" && strings.Contains(e.Error, "MESSAGE 未收到最终 SIP 响应") && e.Level == "warn" {
			found = true
			if strings.Contains(e.Error, testDevice) || strings.Contains(e.Error, "127.0.0.1") {
				t.Error("missing-response diagnostic contains private data")
			}
		}
	}
	if !found {
		t.Fatal("missing MESSAGE response was not diagnosed")
	}

	// Complete the underlying SIP transaction before the test shuts down.
	cam.send(device.Build200OK(message, "", ""))
	if err := cam.svc.Talk(ctx, testChannel, false); err != nil {
		t.Fatal(err)
	}
}

func TestBroadcastDeviceHangup(t *testing.T) {
	for _, transport := range []string{"udp4", "tcp4"} {
		t.Run(transport, func(t *testing.T) { broadcastLoopback(t, model.TalkBroadcast, transport, "remote") })
	}
}

func TestVoiceKeepaliveOffline(t *testing.T) {
	t.Run("broadcast", func(t *testing.T) { broadcastLoopback(t, model.TalkBroadcast, "tcp4", "offline") })
	t.Run("talk", func(t *testing.T) {
		cam := loopback(t, "tcp4")
		cam.register()
		cam.catalog()
		audio := udpCameraSocket(t)
		ctx := control.WithHumanSession(t.Context(), "operator", model.RoleAdmin)
		started := make(chan error, 1)
		go func() { started <- cam.svc.Talk(ctx, testChannel, true) }()
		cam.answerInvite("audio", audio.LocalAddr().(*net.UDPAddr).Port)
		if err := <-started; err != nil {
			t.Fatal(err)
		}
		cam.checkVoiceOffline(ctx)
	})
}

func (c *testCamera) checkVoiceOffline(ctx context.Context) {
	c.t.Helper()
	c.svc.talkMu.Lock()
	broadcast := c.svc.broadcasts[testChannel]
	c.svc.talkMu.Unlock()
	c.message(manscdp.Keepalive{CmdType: manscdp.CmdKeepalive, SN: 5, DeviceID: testDevice, Status: "OFF"})
	if broadcast != nil {
		select {
		case <-broadcast.done:
		case <-time.After(time.Second):
			c.t.Fatal("broadcast sender survived device OFF")
		}
	}
	c.message(manscdp.Keepalive{CmdType: manscdp.CmdKeepalive, SN: 6, DeviceID: testDevice, Status: "OK"})
	if !errors.Is(c.svc.WriteTalkAudio(ctx, testChannel, make([]byte, 160)), model.ErrConflict) {
		c.t.Fatal("previous voice dialog reused after OFF/OK")
	}
	c.svc.talkMu.Lock()
	defer c.svc.talkMu.Unlock()
	if len(c.svc.talks)+len(c.svc.pendingVoice)+len(c.svc.broadcasts) != 0 || c.svc.server.TalkStatusFor(testChannel).Active {
		c.t.Fatal("voice session retained after OFF/OK")
	}
}

func broadcastLoopback(t *testing.T, mode, transport, stop string) {
	cam := loopback(t, transport)
	cam.register()
	cam.catalog()
	diagnostics.Clear()
	audio := udpCameraSocket(t)
	ctx := control.WithHumanSession(t.Context(), "operator", model.RoleAdmin)
	ctx = context.WithValue(ctx, model.TalkModeKey{}, mode)
	started := make(chan error, 1)
	go func() { started <- cam.svc.Talk(ctx, testChannel, true) }()
	resp := device.Build200OK(cam.broadcastMessage(), "", "")
	resp.StatusCode = 100
	cam.send(resp)
	resp.StatusCode = 200
	cam.send(resp)
	invite := cam.request("INVITE")
	invite.RequestURI = "sip:" + cam.svc.cfg.ServerID + "@" + cam.conn.RemoteAddr().String()
	invite.ContentType = "application/sdp"
	invite.Body = fmt.Sprintf("v=0\r\no=%s 0 0 IN IP4 127.0.0.1\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP 8\r\na=recvonly\r\n", testDevice, audio.LocalAddr().(*net.UDPAddr).Port)
	cam.send(invite)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	checkBroadcastDiagnostic(t, 200, "info")
	answer := cam.wait("", "m=audio")
	if answer.StatusCode != 200 || answer.CallID != invite.CallID || !strings.Contains(answer.To, ";tag=") || answer.Contact == "" {
		t.Error("broadcast answer lacks dialog identifiers or contact")
	}
	ack := cam.request("ACK")
	ack.CallID, ack.To, ack.RequestURI = invite.CallID, answer.To, invite.RequestURI
	ack.CSeq = strings.Replace(invite.CSeq, "INVITE", "ACK", 1)
	cam.send(ack)
	hangup := func(callID string) {
		t.Helper()
		bye := cam.request("BYE")
		bye.CallID, bye.To, bye.RequestURI = callID, answer.To, invite.RequestURI
		cam.send(bye)
		for {
			res := cam.wait("", "")
			if res.CallID == callID && res.CSeq == bye.CSeq {
				if res.StatusCode != 200 {
					t.Fatal("broadcast BYE not acknowledged")
				}
				return
			}
		}
	}
	if stop == "remote" {
		hangup("stale@localhost")
	}
	voice := bytes.Repeat([]byte{0xd5}, 320)
	if err := cam.svc.WriteTalkAudio(ctx, testChannel, voice); err != nil {
		t.Fatal(err)
	}
	audio.SetReadDeadline(time.Now().Add(time.Second))
	for range 2 {
		pkt := make([]byte, 1024)
		n, err := audio.Read(pkt)
		if err != nil || n != 172 || !bytes.Equal(pkt[12:n], voice[:160]) {
			t.Fatal("missing broadcast frame", n, err)
		}
		if !strings.Contains(answer.Body, fmt.Sprintf("\r\ny=%010d\r\n", binary.BigEndian.Uint32(pkt[8:12]))) {
			t.Error("RTP sender does not match the SSRC in the broadcast answer")
		}
	}
	if stop == "offline" {
		cam.checkVoiceOffline(ctx)
		return
	}
	if stop == "remote" {
		hangup(invite.CallID)
		if !errors.Is(cam.svc.WriteTalkAudio(ctx, testChannel, voice), model.ErrConflict) {
			t.Fatal("accepted audio after device hung up")
		}
		go func() { started <- cam.svc.Talk(ctx, testChannel, true) }()
		cam.send(device.Build200OK(cam.broadcastMessage(), "", ""))
		if err := cam.svc.Talk(ctx, testChannel, false); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(<-started, context.Canceled) {
			t.Fatal("could not cancel replacement broadcast")
		}
		return
	}
	if err := cam.svc.Talk(ctx, testChannel, false); err != nil {
		t.Fatal(err)
	}
	if cam.svc.WriteTalkAudio(ctx, testChannel, voice) == nil {
		t.Fatal("accepted audio after stop")
	}
	bye := cam.wait("BYE", "")
	if bye.CallID != invite.CallID || bye.From != answer.To || bye.To != invite.From || bye.RequestURI != strings.Trim(invite.Contact, "<>") {
		t.Error("broadcast BYE did not reverse the device-initiated dialog")
	}
}

func TestTalkReject(t *testing.T) {
	for code, want := range map[string]bool{"488": true, "403": false, "486": false, "415": true} {
		msg, ok := talkRejection(errors.New("device rejected: status " + code + " (private)"))
		if ok != want || strings.Contains(msg, "private") || !strings.Contains(msg, code) {
			t.Fatal(msg)
		}
	}
}

func TestBroadcastInviteCanBeInterrupted(t *testing.T) {
	for _, action := range []string{"release", "shutdown", "offline"} {
		t.Run(action, func(t *testing.T) {
			cam := loopback(t, "udp4")
			cam.register()
			cam.catalog()
			ctx := control.WithHumanSession(t.Context(), "operator", model.RoleAdmin)
			ctx = context.WithValue(ctx, model.TalkModeKey{}, model.TalkBroadcast)
			result := make(chan error, 1)
			go func() { result <- cam.svc.Talk(ctx, testChannel, true) }()
			cam.send(device.Build200OK(cam.broadcastMessage(), "", ""))
			stopped := make(chan error, 1)
			switch action {
			case "shutdown":
				go func() { stopped <- cam.svc.Stop() }()
			case "offline":
				cam.message(manscdp.Keepalive{CmdType: manscdp.CmdKeepalive, SN: 5, DeviceID: testDevice, Status: "OFF"})
				stopped <- nil
			default:
				go func() {
					if err := cam.svc.Talk(ctx, testChannel, true); !errors.Is(err, model.ErrConflict) {
						stopped <- errors.New("duplicate invite was not rejected")
						return
					}
					stopped <- cam.svc.Talk(ctx, testChannel, false)
				}()
			}
			select {
			case err := <-stopped:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("blocked by pending invite")
			}
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) && !errors.Is(err, model.ErrDisabled) {
					t.Fatalf("unexpected result: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("invite did not terminate")
			}
			cam.svc.talkMu.Lock()
			defer cam.svc.talkMu.Unlock()
			if len(cam.svc.pendingVoice)+len(cam.svc.broadcasts)+len(cam.svc.talks) != 0 {
				t.Fatal("voice state leaked")
			}
		})
	}
}
