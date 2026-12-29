package sip

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"github.com/mickeyzzc/gb28181-go/psmux"
)

type voiceOffer struct {
	host, transport, setup, codec string
	port                          int
	pt                            uint8
}

// Direct talk offers static PCMA only. Broadcast negotiates the device's
// offer, preferring PCMA to avoid conversion, then PCMU on the same clock.
func parseVoiceOffer(body string, broadcast bool) (voiceOffer, string) {
	var o voiceOffer
	var formats []string
	mapping := map[string]string{}
	direction := ""
	media := false
	for _, raw := range splitCRLF(body) {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "m=") {
			if formats != nil {
				break
			}
			media = true
			f := strings.Fields(line)
			if f[0] != "m=audio" {
				continue
			}
			if len(f) < 4 {
				return o, "音频媒体行不完整"
			}
			o.port, _ = strconv.Atoi(f[1])
			o.transport = strings.ToUpper(f[2])
			formats = f[3:]
			continue
		}
		if media && formats == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "c="):
			f := strings.Fields(line)
			if len(f) != 3 || f[1] != "IP4" {
				return o, "音频接收地址格式不支持"
			}
			o.host = f[2]
		case line == "a=sendonly" || line == "a=inactive" || line == "a=recvonly" || line == "a=sendrecv":
			direction = line
		case strings.HasPrefix(line, "a=setup:"):
			o.setup = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "a=setup:")))
		case formats != nil && strings.HasPrefix(line, "a=rtpmap:"):
			f := strings.Fields(strings.TrimPrefix(line, "a=rtpmap:"))
			if len(f) >= 2 {
				mapping[f[0]] = strings.ToUpper(f[1])
			}
		}
	}
	if o.port <= 0 || o.port > 65535 {
		return o, "音频接收端口无效或已停用"
	}
	if direction == "a=inactive" {
		return o, "音频方向为 inactive，设备停用音频"
	}
	// Some single-channel devices describe the platform's direction in the
	// reverse INVITE. Only an already authorized, REGISTER-bound Broadcast
	// can use this convention. A direct talk answer must still receive.
	if direction == "a=sendonly" && !broadcast {
		return o, "音频方向为 sendonly，设备仅发送"
	}
	switch o.transport {
	case "RTP/AVP":
	case "TCP/RTP/AVP":
		if !broadcast || (o.setup != "passive" && o.setup != "active" && o.setup != "actpass") {
			return o, "TCP 连接角色缺失或不支持"
		}
	default:
		return o, "音频传输协议不支持"
	}
	if ip := net.ParseIP(o.host).To4(); ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
		return o, "音频接收地址无效"
	}
	for _, codec := range []string{"PCMA", "PCMU"} {
		for _, raw := range formats {
			pt, err := strconv.ParseUint(raw, 10, 7)
			if err != nil || (!broadcast && pt != 8) {
				continue
			}
			static := pt == 8 && codec == "PCMA" || pt == 0 && codec == "PCMU"
			if !static && pt < 96 {
				continue
			}
			name, declared := mapping[raw]
			if static && !declared || name == codec+"/8000" || name == codec+"/8000/1" {
				o.pt, o.codec = uint8(pt), codec
				return o, ""
			}
		}
	}
	return o, "音频编码不支持单声道 PCMA 或 PCMU 8 kHz"
}

func (o voiceOffer) answer(port int) string {
	extra := ""
	if o.transport == "TCP/RTP/AVP" {
		role := "passive"
		if o.setup == "passive" {
			role = "active"
		}
		extra = "a=setup:" + role + "\r\na=connection:new\r\n"
	}
	return fmt.Sprintf("m=audio %d %s %d\r\na=rtpmap:%d %s/8000\r\na=sendonly\r\n%s", port, o.transport, o.pt, o.pt, o.codec, extra)
}

// Build the conversion table once from the same G.711 implementation used
// by native RTSP talk. Each 20 ms frame then needs only 160 lookups.
var broadcastMuLaw = func() [256]byte {
	var table [256]byte
	for i := range table {
		table[i] = byte(i)
	}
	var pcm g711.Alaw
	pcm.Unmarshal(table[:])
	encoded, err := g711.Mulaw(pcm).Marshal()
	if err != nil {
		panic("invalid G.711 conversion table")
	}
	copy(table[:], encoded)
	return table
}()

type voiceSocket struct {
	offer    voiceOffer
	conn     net.Conn
	listener *net.TCPListener
	port     int
}

func (v *voiceSocket) bind(peer string) string {
	o := v.offer
	address := net.JoinHostPort(o.host, strconv.Itoa(o.port))
	host, _, err := net.SplitHostPort(peer)
	if err != nil || !net.ParseIP(host).Equal(net.ParseIP(o.host)) {
		return "媒体地址与信令来源不一致"
	}
	if o.transport == "RTP/AVP" {
		c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(o.host), Port: o.port})
		if err != nil {
			return "UDP 音频端口打开失败"
		}
		v.conn, v.port = c, c.LocalAddr().(*net.UDPAddr).Port
		return ""
	}
	if o.setup == "passive" {
		if o.port == 9 {
			return "TCP 被动接收端口无效"
		}
		c, err := net.DialTimeout("tcp4", address, 2*time.Second)
		if err != nil {
			return "无法连接设备的 TCP 音频端口"
		}
		v.conn, v.port = c, c.LocalAddr().(*net.TCPAddr).Port
		return ""
	}
	l, err := net.ListenTCP("tcp4", nil)
	if err != nil {
		return "TCP 音频监听端口打开失败"
	}
	v.listener, v.port = l, l.Addr().(*net.TCPAddr).Port
	return ""
}

func (v *voiceSocket) connect(ctx context.Context) bool {
	if v.listener == nil {
		return ctx.Err() == nil
	}
	defer v.listener.Close()
	stop := context.AfterFunc(ctx, func() { _ = v.listener.Close() })
	defer stop()
	_ = v.listener.SetDeadline(time.Now().Add(4 * time.Second))
	for {
		c, err := v.listener.AcceptTCP()
		if err != nil {
			return false
		}
		if c.RemoteAddr().(*net.TCPAddr).IP.Equal(net.ParseIP(v.offer.host)) {
			v.conn = c
			return ctx.Err() == nil
		}
		c.Close()
	}
}

func (v *voiceSocket) close() {
	if v.listener != nil {
		v.listener.Close()
	}
	if v.conn != nil {
		v.conn.Close()
	}
}

func (v *voiceSocket) send(pkt []byte) error {
	if v.offer.transport == "TCP/RTP/AVP" {
		_ = v.conn.SetWriteDeadline(time.Now().Add(time.Second))
		return psmux.WriteFramedRTP(v.conn, pkt)
	}
	_, err := v.conn.Write(pkt)
	return err
}
