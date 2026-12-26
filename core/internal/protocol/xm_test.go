package protocol

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

const xmTestSession = 0x142

// 模拟设备使用独立的服务端解帧逻辑，net.Pipe 不接触真实摄像头。
type xmMock struct {
	conn net.Conn
	seq  uint32
}

func (m *xmMock) receive(expected uint16) ([]byte, error) {
	var header [20]byte
	if _, err := io.ReadFull(m.conn, header[:]); err != nil {
		return nil, err
	}
	cmd := binary.LittleEndian.Uint16(header[14:])
	length := binary.LittleEndian.Uint32(header[16:])
	id := binary.LittleEndian.Uint32(header[4:])
	seq := binary.LittleEndian.Uint32(header[8:])
	if header[0] != 255 || cmd != expected || seq != m.seq || length > 1<<20 || (cmd == xmLogin && id != 0) || (cmd != xmLogin && id != xmTestSession) {
		return nil, fmt.Errorf("invalid packet command=%d sequence=%d", cmd, seq)
	}
	m.seq++
	payload := make([]byte, length)
	_, err := io.ReadFull(m.conn, payload)
	return payload, err
}

func (m *xmMock) reply(cmd uint16, jsonText string) error {
	data := []byte(jsonText + "\n\x00")
	var header [20]byte
	header[0] = 255
	binary.LittleEndian.PutUint32(header[4:], xmTestSession)
	binary.LittleEndian.PutUint32(header[8:], m.seq-1)
	binary.LittleEndian.PutUint16(header[14:], cmd)
	binary.LittleEndian.PutUint32(header[16:], uint32(len(data)))
	if _, err := m.conn.Write(header[:]); err != nil {
		return err
	}
	_, err := m.conn.Write(data)
	return err
}

func (m *xmMock) accept(cmd uint16, object any) error {
	data, err := m.receive(cmd)
	if err != nil {
		return err
	}
	if !bytes.HasSuffix(data, []byte{10, 0}) {
		return errors.New("missing JSON terminator")
	}
	if err := json.Unmarshal(data[:len(data)-2], object); err != nil {
		return err
	}
	return m.reply(cmd+1, "{\"Ret\":100,\"AliveInterval\":1}")
}

func xmTestAdapter(t *testing.T, handle func(*xmMock) error) (*XMAdapter, <-chan error) {
	t.Helper()
	complete := make(chan error, 1)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || addr != "127.0.0.1:34567" {
			return nil, errors.New("wrong local endpoint")
		}
		client, server := net.Pipe()
		server.SetDeadline(time.Now().Add(5 * time.Second))
		go func() {
			defer server.Close()
			m := &xmMock{conn: server}
			if handle == nil {
				if _, err := m.receive(xmLogin); err != nil {
					complete <- err
					return
				}
				complete <- m.reply(xmLogin+1, "{\"Ret\":106,\"Debug\":\"private-response\"}")
				return
			}
			var auth struct{ UserName, PassWord, LoginType, EncryptType string }
			if err := m.accept(xmLogin, &auth); err != nil {
				complete <- err
				return
			}
			if auth.UserName != "test-user" || auth.PassWord != xmLoginField("mock-sign-in") || auth.LoginType != "DVRIP-Web" || auth.EncryptType != "MD5" {
				complete <- errors.New("wrong login format")
				return
			}
			complete <- handle(m)
		}()
		return client, nil
	}
	cfg := model.DeviceConfig{ID: "mock-camera", Protocol: model.ProtocolXM, Username: "test-user", Password: "mock-sign-in", RTSPURL: "rtsp://127.0.0.1:8554/main", XMChannel: 2}
	a := NewXMAdapter(cfg, &http.Client{Transport: &http.Transport{DialContext: dial}}, nil)
	t.Cleanup(func() { a.Close() })
	return a, complete
}

func xmWait(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("mock camera timed out")
	}
}

func TestXMPreviewIndependentOfDVRIP(t *testing.T) {
	a, done := xmTestAdapter(t, nil)
	if a.Device().Protocol != model.ProtocolXM {
		t.Fatal("lost original protocol")
	}
	source, err := a.SourceURL(t.Context())
	if err != nil || !strings.HasSuffix(source, "@127.0.0.1:8554/main") {
		t.Fatal("missing RTSP source")
	}
	if err := a.Talk(t.Context(), true); err == nil || strings.Contains(err.Error(), "private-response") || strings.Contains(err.Error(), "mock-sign-in") {
		t.Fatal("login rejection not sanitized")
	}
	xmWait(t, done)
	if after, err := a.SourceURL(t.Context()); err != nil || source != after {
		t.Fatal("control failure affected RTSP")
	}
	for _, addr := range []string{"", "127.0.0.1:0", "127.0.0.1:99999", "http://127.0.0.1:34567", "user@127.0.0.1", "203.0.113.10:34567"} {
		if xmAddress(addr) != "" {
			t.Fatal("accepted malformed or public endpoint")
		}
	}
}

func TestXMPTZStop(t *testing.T) {
	for _, automatic := range []bool{true, false} {
		t.Run(fmt.Sprint(automatic), func(t *testing.T) {
			a, done := xmTestAdapter(t, func(m *xmMock) error {
				for _, preset := range []int{65535, -1} {
					var request struct {
						OPPTZControl struct {
							Command   string
							Parameter struct{ Channel, Step, Preset int }
						}
					}
					if err := m.accept(xmPTZ, &request); err != nil {
						return err
					}
					cmd := request.OPPTZControl
					if cmd.Command != "DirectionRight" || cmd.Parameter.Channel != 2 || cmd.Parameter.Step != 5 || cmd.Parameter.Preset != preset {
						return errors.New("PTZ movement or stop mismatch")
					}
				}
				return nil
			})
			duration := 1000
			if automatic {
				duration = 150
			}
			if err := a.PTZ(t.Context(), model.PTZCommand{Direction: model.PTZRight, Speed: 0.5, DurationMS: duration}); err != nil {
				t.Fatal(err)
			}
			if !automatic {
				if err := a.PTZ(t.Context(), model.PTZCommand{Direction: model.PTZStop}); err != nil {
					t.Fatal(err)
				}
			}
			xmWait(t, done)
			if err := a.PTZ(t.Context(), model.PTZCommand{Direction: model.PTZStop}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestXMTalk(t *testing.T) {
	voice := bytes.Repeat([]byte{0x55, 0xd5}, 160)
	a, done := xmTestAdapter(t, func(m *xmMock) error {
		for i, cmd := range []uint16{xmTalkClaim, xmTalk} {
			var body struct {
				OPTalk struct {
					Action      string
					Channel     int
					AudioFormat struct{ EncodeType string }
				}
			}
			if err := m.accept(cmd, &body); err != nil {
				return err
			}
			if body.OPTalk.Action != []string{"Claim", "Start"}[i] || body.OPTalk.Channel != 2 || body.OPTalk.AudioFormat.EncodeType != "G711_ALAW" {
				return errors.New("incorrect talk setup")
			}
		}
		p, err := m.receive(xmTalkAudio)
		if err != nil {
			return err
		}
		if len(p) != 328 || !bytes.Equal(p[:8], []byte{0, 0, 1, 0xfa, 14, 2, 64, 1}) || !bytes.Equal(p[8:], voice) {
			return errors.New("incorrect G.711A packet")
		}
		stop, err := m.receive(xmTalk)
		if err != nil {
			return err
		}
		if !bytes.Contains(stop, []byte("\"Action\":\"Stop\"")) {
			return errors.New("missing talk stop")
		}
		return nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if !errors.Is(a.WriteTalkAudio(ctx, voice), model.ErrDisabled) {
		t.Fatal("accepted audio before start")
	}
	if err := a.Talk(ctx, true); err != nil {
		t.Fatal(err)
	}
	cancel()
	if !errors.Is(a.Talk(t.Context(), true), model.ErrConflict) {
		t.Fatal("accepted concurrent talk")
	}
	for _, part := range [][]byte{voice[:100], voice[100:]} {
		if err := a.WriteTalkAudio(t.Context(), part); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Talk(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	xmWait(t, done)
	if !errors.Is(a.WriteTalkAudio(t.Context(), voice), model.ErrDisabled) {
		t.Fatal("accepted audio after stop")
	}
}

func TestXMTalkTail(t *testing.T) {
	for _, size := range []int{1, 160, 319, 320, 321, 480} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			voice := bytes.Repeat([]byte{0xaa}, size)
			a, done := xmTestAdapter(t, func(m *xmMock) error {
				for _, cmd := range []uint16{xmTalkClaim, xmTalk} {
					var body map[string]any
					if err := m.accept(cmd, &body); err != nil {
						return err
					}
				}
				want := append(bytes.Clone(voice), bytes.Repeat([]byte{0xd5}, (320-size%320)%320)...)
				for len(want) > 0 {
					packet, err := m.receive(xmTalkAudio)
					if err != nil {
						return err
					}
					if len(packet) != 328 || !bytes.Equal(packet[8:], want[:320]) {
						return errors.New("missing tail or incorrect A-law silence")
					}
					want = want[320:]
				}
				_, err := m.receive(xmTalk)
				return err
			})
			if err := a.Talk(t.Context(), true); err != nil {
				t.Fatal(err)
			}
			if err := a.WriteTalkAudio(t.Context(), voice); err != nil {
				t.Fatal(err)
			}
			if err := a.Talk(t.Context(), false); err != nil {
				t.Fatal(err)
			}
			xmWait(t, done)
		})
	}
}

func TestXMAlarmSubscription(t *testing.T) {
	a, done := xmTestAdapter(t, func(m *xmMock) error {
		var subscribe map[string]any
		if err := m.accept(xmAlarmSubscribe, &subscribe); err != nil {
			return err
		}
		if subscribe["Name"] != "" {
			return errors.New("incorrect subscribe command")
		}
		for _, item := range []string{
			"{\"Channel\":2,\"Status\":\"Stop\",\"Event\":\"HumanDetect\"}",
			"{\"Channel\":0,\"Status\":\"Start\",\"Event\":\"HumanDetect\"}",
			"{\"Channel\":2,\"Status\":\"Start\",\"Event\":\"VideoMotion\"}",
		} {
			if err := m.reply(xmAlarmPush, "{\"AlarmInfo\":"+item+"}"); err != nil {
				return err
			}
		}
		if err := m.accept(xmKeepAlive, &subscribe); err != nil {
			return err
		}
		if err := m.reply(xmAlarmPush, "{\"AlarmInfo\":{\"Channel\":\"2\",\"Status\":\"Start\",\"Event\":\"HumanDetect\"}}"); err != nil {
			return err
		}
		var b [1]byte
		if _, err := m.conn.Read(b[:]); err != io.EOF {
			return errors.New("subscription socket not closed on cancellation")
		}
		return nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, err := a.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a.EventStatus() != "subscribed" {
		t.Fatal("missing XM subscription state")
	}
	for _, kind := range []model.EventType{model.EventMotion, model.EventHuman} {
		select {
		case event, ok := <-events:
			if !ok || event.Type != kind || event.DeviceID != a.Device().ID || event.Data["source"] != "xm" {
				t.Fatal("alarm event or channel mismatch")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no event")
		}
	}
	cancel()
	xmWait(t, done)
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("event after cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("subscription did not exit")
	}
	if a.EventStatus() != "idle" {
		t.Fatal("stale XM subscription state")
	}
}
