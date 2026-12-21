package protocol

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"camera-hub/internal/model"
)

// XM DVRIP-Web 本地接口。报文格式参考 go2rtc/pkg/dvrip 和 OpenIPC/python-dvr。
// 一项操作独占一条连接，避免对讲数据、告警推送和控制回执相互干扰。
const (
	xmLogin          = 1000
	xmKeepAlive      = 1006
	xmPTZ            = 1400
	xmTalk           = 1430
	xmTalkAudio      = 1432
	xmTalkClaim      = 1434
	xmAlarmSubscribe = 1500
	xmAlarmPush      = 1504
)

type xmSession struct {
	net.Conn
	id        uint32
	seq       uint32
	heartbeat time.Duration
}

type xmReply struct {
	Ret           int
	SessionID     string
	AliveInterval int
	AlarmInfo     struct {
		Channel json.Number
		Event   string
		Status  string
	}
}

var errXMReply = errors.New("XM 设备响应无效")

// 设备要求的 DVRIP-Web 登录字段，仅在本地会话握手期间生成，不写入配置或 URL。
func xmLoginField(password string) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	sum := md5.Sum([]byte(password))
	var encoded [8]byte
	for i := range encoded {
		encoded[i] = alphabet[(int(sum[i*2])+int(sum[i*2+1]))%len(alphabet)]
	}
	return string(encoded[:])
}

func (a *XMAdapter) connect(ctx context.Context) (*xmSession, error) {
	if a.dial == nil || a.endpoint == "" || a.user == "" || a.channel < 0 || a.channel > 255 {
		return nil, errors.New("XM 控制需要局域网地址、设备用户名、有效通道和受控网络连接")
	}
	if a.life.Err() != nil {
		return nil, model.ErrDisabled
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := a.dial(ctx, "tcp", a.endpoint)
	if err != nil {
		return nil, errors.New("无法连接 XM 本地 DVRIP 服务")
	}
	// 登录前再次确认实际连接对端，避免把设备认证字段发往公网。
	if peer, ok := conn.RemoteAddr().(*net.TCPAddr); ok && !peer.IP.IsPrivate() && !peer.IP.IsLoopback() && !peer.IP.IsLinkLocalUnicast() {
		conn.Close()
		return nil, errors.New("XM 仅支持局域网设备")
	}
	s := &xmSession{Conn: conn}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	reply, err := s.request(ctx, xmLogin, map[string]any{
		"EncryptType": "MD5", "LoginType": "DVRIP-Web", "UserName": a.user, "PassWord": xmLoginField(a.password),
	})
	if !stop() || ctx.Err() != nil || a.life.Err() != nil {
		conn.Close()
		return nil, errors.New("XM 登录超时或已取消")
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	if s.id == 0 {
		id, err := strconv.ParseUint(reply.SessionID, 0, 32)
		if err != nil || id == 0 {
			conn.Close()
			return nil, errXMReply
		}
		s.id = uint32(id)
	}
	if reply.AliveInterval <= 0 {
		reply.AliveInterval = 20
	}
	s.heartbeat = time.Duration(min(reply.AliveInterval, 60)) * time.Second / 2
	return s, nil
}

func xmDeadline(ctx context.Context) time.Time {
	d := time.Now().Add(3 * time.Second)
	if earlier, ok := ctx.Deadline(); ok && earlier.Before(d) {
		return earlier
	}
	return d
}

func (s *xmSession) write(ctx context.Context, cmd uint16, payload []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	frame := make([]byte, 20+len(payload))
	frame[0] = 0xff
	binary.LittleEndian.PutUint32(frame[4:], s.id)
	binary.LittleEndian.PutUint32(frame[8:], s.seq)
	binary.LittleEndian.PutUint16(frame[14:], cmd)
	binary.LittleEndian.PutUint32(frame[16:], uint32(len(payload)))
	copy(frame[20:], payload)
	s.seq++
	if err := s.SetWriteDeadline(xmDeadline(ctx)); err != nil {
		return err
	}
	_, err := io.Copy(s.Conn, bytes.NewReader(frame))
	return err
}

func (s *xmSession) sendJSON(ctx context.Context, cmd uint16, body map[string]any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return errors.New("无法生成 XM 请求")
	}
	return s.write(ctx, cmd, append(payload, '\n', 0))
}

func (s *xmSession) command(name string, value any) map[string]any {
	m := map[string]any{"Name": name, "SessionID": fmt.Sprintf("0x%08X", s.id)}
	if value != nil {
		m[name] = value
	}
	return m
}

func (s *xmSession) read(deadline time.Time) (uint16, xmReply, error) {
	var reply xmReply
	if err := s.SetReadDeadline(deadline); err != nil {
		return 0, reply, err
	}
	var h [20]byte
	if _, err := io.ReadFull(s.Conn, h[:]); err != nil {
		return 0, reply, err
	}
	id := binary.LittleEndian.Uint32(h[4:])
	cmd := binary.LittleEndian.Uint16(h[14:])
	n := binary.LittleEndian.Uint32(h[16:])
	if h[0] != 0xff || n == 0 || n > 1<<20 || (s.id != 0 && id != s.id) {
		return 0, reply, errXMReply
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(s.Conn, p); err != nil {
		return 0, reply, err
	}
	if cmd == xmTalkAudio {
		return cmd, reply, nil
	}
	if err := json.Unmarshal(bytes.TrimRight(p, "\x00\r\n "), &reply); err != nil {
		return 0, reply, errXMReply
	}
	if cmd == xmLogin+1 && s.id == 0 {
		s.id = id
	}
	return cmd, reply, nil
}

func (s *xmSession) request(ctx context.Context, cmd uint16, body map[string]any) (xmReply, error) {
	if err := s.sendJSON(ctx, cmd, body); err != nil {
		return xmReply{}, err
	}
	got, reply, err := s.read(xmDeadline(ctx))
	if err != nil {
		return xmReply{}, err
	}
	if got != cmd+1 {
		return xmReply{}, errXMReply
	}
	if reply.Ret != 100 {
		// 回复可能包含设备信息，不将任何原始回复带入日志。
		if cmd == xmLogin {
			return xmReply{}, fmt.Errorf("XM 设备拒绝登录（%d）", reply.Ret)
		}
		return xmReply{}, fmt.Errorf("XM 设备拒绝操作（%d）", reply.Ret)
	}
	return reply, nil
}
