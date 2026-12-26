package protocol

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/model"
)

// XMAdapter 的预览和录像只依赖 RTSP。启用相应能力后才建立 DVRIP 连接。
// 设备须开放本地 DVRIP-Web 服务，不需要厂商云账号或 Android SDK。
type XMAdapter struct {
	subscriptionStatus
	*RTSPAdapter
	endpoint, user, password string
	channel                  int
	life                     context.Context
	cancel                   context.CancelFunc
	mu                       sync.Mutex
	move                     *xmMove
	talk                     *xmSession
	pending                  []byte
}

type xmMove struct {
	session *xmSession
	command string
	speed   int
	timer   *time.Timer
}

func NewXMAdapter(cfg model.DeviceConfig, client *http.Client, _ *Go2RTCClient) *XMAdapter {
	return newXMAdapter(cfg, nativeOptions{client: client})
}

func newXMAdapter(cfg model.DeviceConfig, opts nativeOptions) *XMAdapter {
	rtsp := newRTSPAdapter(cfg, opts)
	life, cancel := context.WithCancel(context.Background())
	a := &XMAdapter{RTSPAdapter: rtsp, user: cfg.Username, password: cfg.Password, channel: cfg.XMChannel, life: life, cancel: cancel}
	address := strings.TrimSpace(cfg.XMEndpoint)
	if u, err := url.Parse(rtsp.source); err == nil {
		if address == "" {
			address = u.Hostname()
		}
		if a.user == "" && u.User != nil {
			a.user = u.User.Username()
			a.password, _ = u.User.Password()
		}
	}
	a.endpoint = xmAddress(address)
	return a
}

func xmAddress(raw string) string {
	if raw == "" || strings.ContainsAny(raw, "/?#@ \\") {
		return ""
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		if strings.Contains(raw, ":") && net.ParseIP(raw) == nil {
			return ""
		}
		host, port = raw, "34567"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || host == "" {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
		return ""
	}
	return net.JoinHostPort(host, port)
}

var xmDirections = map[model.PTZDirection]string{
	model.PTZUp: "DirectionUp", model.PTZDown: "DirectionDown", model.PTZRight: "DirectionRight",
	model.PTZLeft: "DirectionLeft", model.PTZIn: "ZoomTile", model.PTZOut: "ZoomWide",
}

// OPPTZControl 要求结束指令与开始指令方向和速度一致。
func (m *xmMove) body(channel int, stop bool) map[string]any {
	preset := 65535
	if stop {
		preset = -1
	}
	return m.session.command("OPPTZControl", map[string]any{
		"Command": m.command,
		"Parameter": map[string]any{
			"Channel": channel, "Step": m.speed, "Preset": preset, "Pattern": "SetBegin", "MenuOpts": "Enter", "Tour": 0,
			"AUX":   map[string]any{"Number": 0, "Status": "On"},
			"POINT": map[string]int{"bottom": 0, "left": 0, "right": 0, "top": 0},
		},
	})
}

func (a *XMAdapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cmd.Direction == model.PTZStop {
		return a.stopMoveLocked()
	}
	if a.talk != nil {
		return model.ErrConflict
	}
	direction, ok := xmDirections[cmd.Direction]
	if !ok || math.IsNaN(cmd.Speed) || math.IsInf(cmd.Speed, 0) {
		return model.ErrUnsupported
	}
	if err := a.stopMoveLocked(); err != nil {
		return err
	}
	s, err := a.connect(ctx)
	if err != nil {
		return err
	}
	m := &xmMove{session: s, command: direction, speed: int(math.Round(min(1, max(0, cmd.Speed))*7)) + 1}
	a.move = m
	// 硬超时从发命令开始计时。即使回执丢失，也会在同一会话上尝试停止。
	limit := time.Duration(cmd.DurationMS) * time.Millisecond
	if limit <= 0 || limit > 2*time.Second {
		limit = 2 * time.Second
	}
	request, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	stopAt := time.Now().Add(limit)
	if _, err = s.request(request, xmPTZ, m.body(a.channel, false)); err != nil {
		_ = a.stopMoveLocked()
		return err
	}
	m.timer = time.AfterFunc(time.Until(stopAt), func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.move == m {
			_ = a.stopMoveLocked()
		}
	})
	return nil
}

func (a *XMAdapter) stopMoveLocked() error {
	m := a.move
	if m == nil {
		return nil
	}
	a.move = nil
	if m.timer != nil {
		m.timer.Stop()
	}
	defer m.session.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := m.session.request(ctx, xmPTZ, m.body(a.channel, true))
	return err
}

func (a *XMAdapter) talkBody(s *xmSession, action string) map[string]any {
	return s.command("OPTalk", map[string]any{
		"Action": action, "Channel": a.channel,
		"AudioFormat": map[string]string{"EncodeType": "G711_ALAW"},
	})
}

// Talk 由 control.TalkController 申请和释放。监听仍使用 RTSP 预览的音轨。
func (a *XMAdapter) Talk(ctx context.Context, on bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !on {
		return a.stopTalkLocked(true)
	}
	if a.talk != nil || a.move != nil {
		return model.ErrConflict
	}
	s, err := a.connect(ctx)
	if err != nil {
		return err
	}
	if _, err = s.request(ctx, xmTalkClaim, a.talkBody(s, "Claim")); err != nil {
		s.Close()
		return err
	}
	if _, err = s.request(ctx, xmTalk, a.talkBody(s, "Start")); err != nil {
		s.Close()
		return err
	}
	// 握手设置的短读超时不能沿用到整个对讲期。关闭会话时会主动关闭连接。
	if err = s.SetReadDeadline(time.Time{}); err != nil || ctx.Err() != nil || a.life.Err() != nil {
		s.Close()
		return model.ErrDisabled
	}
	a.talk = s
	// 有的设备会在同一连接上传回音，及时读走，避免阻塞写入。
	go func() {
		_, _ = io.Copy(io.Discard, s.Conn)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.talk == s {
			a.talk = nil
			a.pending = nil
		}
		_ = s.Close()
	}()
	return nil
}

const xmTalkSamples = 320 // 40 ms，8 kHz 单声道。

func writeXMTalkBlock(ctx context.Context, s *xmSession, data []byte) error {
	var block [8 + xmTalkSamples]byte
	block[2], block[3], block[4], block[5] = 1, 0xfa, 14, 2
	binary.LittleEndian.PutUint16(block[6:], xmTalkSamples)
	n := copy(block[8:], data)
	for i := 8 + n; i < len(block); i++ {
		block[i] = 0xd5 // G.711 A-law 静音
	}
	return s.write(ctx, xmTalkAudio, block[:])
}

func (a *XMAdapter) stopTalkLocked(flush bool) error {
	s := a.talk
	if s == nil {
		return nil
	}
	a.talk = nil
	tail := a.pending
	a.pending = nil
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if flush && len(tail) > 0 {
		if err := writeXMTalkBlock(ctx, s, tail); err != nil {
			return err
		}
	}
	return s.sendJSON(ctx, xmTalk, a.talkBody(s, "Stop"))
}

func (a *XMAdapter) WriteTalkAudio(ctx context.Context, alaw []byte) error {
	if len(alaw) == 0 || len(alaw) > 8000 {
		return model.ErrUnsupported
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.talk == nil {
		return model.ErrDisabled
	}
	a.pending = append(a.pending, alaw...)
	for len(a.pending) >= xmTalkSamples {
		if err := writeXMTalkBlock(ctx, a.talk, a.pending[:xmTalkSamples]); err != nil {
			a.talk.Close()
			a.talk = nil
			a.pending = nil
			return err
		}
		a.pending = a.pending[xmTalkSamples:]
	}
	return nil
}

func (a *XMAdapter) Close() error {
	mediaErr := a.RTSPAdapter.Close()
	a.cancel()
	a.mu.Lock()
	defer a.mu.Unlock()
	return errors.Join(mediaErr, a.stopMoveLocked(), a.stopTalkLocked(false))
}
