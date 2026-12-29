package gb28181

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"github.com/mickeyzzc/gb28181-go/device"
	"github.com/pion/rtp"
)

func TestBroadcastNegotiatedG711(t *testing.T) {
	for _, tc := range []struct {
		setup, codec string
		pt           int
	}{
		{"", "PCMU", 0}, {"", "PCMA", 97}, {"active", "PCMA", 8}, {"passive", "PCMU", 98},
	} {
		t.Run(tc.setup+tc.codec, func(t *testing.T) {
			cam := loopback(t, "udp4")
			cam.register()
			cam.catalog()
			ctx := control.WithHumanSession(t.Context(), "operator", model.RoleAdmin)
			ctx = context.WithValue(ctx, model.TalkModeKey{}, model.TalkAuto)
			started := make(chan error, 1)
			go func() { started <- cam.svc.Talk(ctx, testChannel, true) }()
			cam.send(device.Build200OK(cam.broadcastMessage(), "", ""))
			udp := udpCameraSocket(t)
			port := udp.LocalAddr().(*net.UDPAddr).Port
			var listener *net.TCPListener
			transport, setup := "RTP/AVP", ""
			if tc.setup != "" {
				transport = "TCP/RTP/AVP"
				setup = "a=setup:" + tc.setup + "\r\na=connection:new\r\n"
				port = 9
				if tc.setup == "passive" {
					var err error
					listener, err = net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
					if err != nil {
						t.Fatal("TCP setup failed")
					}
					defer listener.Close()
					port = listener.Addr().(*net.TCPAddr).Port
				}
			}
			invite := cam.request("INVITE")
			invite.ContentType = "application/sdp"
			invite.Body = fmt.Sprintf("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d %s %d\r\na=rtpmap:%d %s/8000\r\na=recvonly\r\n%s", port, transport, tc.pt, tc.pt, tc.codec, setup)
			if tc.codec == "PCMA" {
				invite.Body = strings.Replace(invite.Body, "a=recvonly", "a=sendonly", 1)
				// An unrelated SDP host must never receive this camera's audio.
				invite.Body = strings.Replace(invite.Body, "c=IN IP4 127.0.0.1", "c=IN IP4 192.0.2.1", 1)
			}
			cam.send(invite)
			answer := cam.wait("", "")
			if answer.StatusCode != 200 || !strings.Contains(answer.Body, fmt.Sprintf("%s %d\r\na=rtpmap:%d %s/8000", transport, tc.pt, tc.pt, tc.codec)) || !strings.Contains(answer.Body, "a=sendonly") {
				t.Fatal("wrong SDP answer")
			}
			ack := cam.request("ACK")
			ack.CallID, ack.To, ack.RequestURI = invite.CallID, answer.To, invite.RequestURI
			ack.CSeq = strings.Replace(invite.CSeq, "INVITE", "ACK", 1)
			cam.send(ack)
			var conn net.Conn = udp
			var err error
			switch tc.setup {
			case "active":
				if !strings.Contains(answer.Body, "a=setup:passive") {
					t.Fatal("missing passive answer")
				}
				select {
				case <-started:
					t.Fatal("reported success before TCP connected")
				default:
				}
				_, line, _ := strings.Cut(answer.Body, "m=audio ")
				conn, err = net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strings.Fields(line)[0]), time.Second)
			case "passive":
				if !strings.Contains(answer.Body, "a=setup:active") {
					t.Fatal("missing active answer")
				}
				listener.SetDeadline(time.Now().Add(time.Second))
				conn, err = listener.Accept()
			}
			if err != nil {
				t.Fatal("TCP did not connect")
			}
			defer conn.Close()
			if err := <-started; err != nil {
				t.Fatal("broadcast rejected")
			}
			frame := bytes.Repeat([]byte{0x2a, 0x55, 0xaa, 0xd5}, 40)
			want := frame
			if tc.codec == "PCMU" {
				var pcm g711.Alaw
				pcm.Unmarshal(frame)
				want, err = g711.Mulaw(pcm).Marshal()
				if err != nil || bytes.Equal(want, frame) {
					t.Fatal("bad fixture")
				}
			}
			conn.SetReadDeadline(time.Now().Add(time.Second))
			var last rtp.Packet
			for i := range 2 {
				if err := cam.svc.WriteTalkAudio(ctx, testChannel, frame); err != nil {
					t.Fatal("audio write rejected")
				}
				buf := make([]byte, 172)
				var n int
				if tc.setup == "" {
					n, err = conn.Read(buf)
				} else {
					var size uint16
					if binary.Read(conn, binary.BigEndian, &size) != nil || int(size) != len(buf) {
						t.Fatal("missing RFC4571 packet")
					}
					n, err = io.ReadFull(conn, buf)
				}
				var pkt rtp.Packet
				if err != nil || pkt.Unmarshal(buf[:n]) != nil || int(pkt.PayloadType) != tc.pt || !bytes.Equal(pkt.Payload, want) || !strings.Contains(answer.Body, "y="+fmt.Sprintf("%010d", pkt.SSRC)) {
					t.Fatal("RTP differs from negotiated audio")
				}
				if i > 0 && (pkt.SequenceNumber != last.SequenceNumber+1 || pkt.Timestamp != last.Timestamp+160) {
					t.Fatal("wrong clock for " + strconv.Itoa(tc.pt))
				}
				last = pkt
			}
			if err := cam.svc.Talk(ctx, testChannel, false); err != nil {
				t.Fatal(err)
			}
			cam.wait("BYE", "")
		})
	}
}
