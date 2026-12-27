package protocol

// 标准回传使用 gortsplib examples/client-play-backchannel 的工作流。
// MULTITRANS 的握手和声道参考 AlexxIT/go2rtc pkg/multitrans/client.go
// b6da8ed566ac (MIT). 使用项目出站策略、gortsplib 消息编解码和鉴权。
import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/sdp"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"github.com/google/uuid"
	"github.com/pion/rtp"
)

type nativeVoice struct {
	cancel context.CancelFunc
	close  func()
	write  func([]byte) error
}

func (n *nativeMedia) Talk(ctx context.Context, on bool) error {
	if n == nil {
		return model.ErrDisabled
	}
	n.voiceMu.Lock()
	if !on {
		v := n.voice
		n.voice = nil
		n.voiceMu.Unlock()
		if v != nil {
			v.cancel()
			if v.close != nil {
				v.close()
			}
		}
		return nil
	}
	if n.closed || n.dial == nil || n.source == nil {
		n.voiceMu.Unlock()
		return model.ErrDisabled
	}
	if n.voice != nil {
		n.voiceMu.Unlock()
		return model.ErrConflict
	}
	setup, cancel := context.WithTimeout(ctx, 10*time.Second)
	v := &nativeVoice{cancel: cancel}
	n.voice = v
	n.voiceMu.Unlock()
	defer cancel()
	src, err := n.source(setup)
	var writer func([]byte) error
	var closeLink func()
	if err == nil {
		if n.multitrans {
			writer, closeLink, err = n.openMultitrans(setup, src)
		} else {
			writer, closeLink, err = n.openBackchannel(setup, src)
		}
	}
	n.voiceMu.Lock()
	if n.voice != v || setup.Err() != nil || err != nil || writer == nil {
		if n.voice == v {
			n.voice = nil
		}
		n.voiceMu.Unlock()
		if closeLink != nil {
			closeLink()
		}
		if errors.Is(err, model.ErrUnsupported) || errors.Is(err, model.ErrInvalidCredentials) {
			return err
		}
		if setup.Err() != nil {
			return setup.Err()
		}
		return errors.New("设备原生对讲协商失败，请核对设备权限、回传协议及音频格式")
	}
	v.write, v.close = writer, closeLink
	n.voiceMu.Unlock()
	return nil
}

func (n *nativeMedia) WriteTalkAudio(ctx context.Context, alaw []byte) error {
	if n == nil {
		return model.ErrDisabled
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	n.voiceMu.Lock()
	defer n.voiceMu.Unlock()
	if n.voice == nil || n.voice.write == nil || n.closed {
		return model.ErrDisabled
	}
	if len(alaw) == 0 || len(alaw) > 8000 {
		return model.ErrUnsupported
	}
	if err := n.voice.write(alaw); err != nil {
		return errors.New("设备音频回传已中断")
	}
	return nil
}

func (n *nativeMedia) openBackchannel(ctx context.Context, src string) (func([]byte) error, func(), error) {
	client, u, err := media.RTSPClient(src, n.dial, true)
	if err != nil {
		return nil, nil, err
	}
	var once sync.Once
	closeLink := func() { once.Do(client.Close) }
	stop := context.AfterFunc(ctx, closeLink)
	defer stop()
	desc, response, err := client.Describe(u)
	if err != nil {
		return nil, closeLink, media.ErrSource
	}
	// gortsplib 会把全为 sendonly 的描述当作摄像机错误。独立语音端点可只有一条回传轨。
	// 只在设备确实给出一条音频且显式声明方向时恢复，不猜测普通音轨。
	if len(desc.Medias) == 1 && desc.Medias[0].Type == description.MediaTypeAudio && !desc.Medias[0].IsBackChannel {
		var raw sdp.SessionDescription
		if raw.Unmarshal(response.Body) == nil && len(raw.MediaDescriptions) == 1 {
			if _, ok := raw.MediaDescriptions[0].Attribute("sendonly"); ok {
				desc.Medias[0].IsBackChannel = true
			}
		}
	}
	var track *description.Media
	var codec *format.G711
	for _, m := range desc.Medias {
		if !m.IsBackChannel || m.Type != description.MediaTypeAudio {
			continue
		}
		for _, f := range m.Formats {
			if g, ok := f.(*format.G711); ok && g.SampleRate == 8000 && g.ChannelCount == 1 {
				track, codec = m, g
				if !g.MULaw {
					break
				}
			}
		}
		if codec != nil && !codec.MULaw {
			break
		}
	}
	if codec == nil {
		return nil, closeLink, model.ErrUnsupported
	}
	if _, err = client.Setup(desc.BaseURL, track, 0, 0); err != nil {
		return nil, closeLink, media.ErrSource
	}
	if _, err = client.Play(nil); err != nil {
		return nil, closeLink, media.ErrSource
	}
	if !stop() || ctx.Err() != nil {
		return nil, closeLink, media.ErrClosed
	}
	write, err := g711Writer(codec, func(p *rtp.Packet) error { return client.WritePacketRTP(track, p) })
	return write, closeLink, err
}

func g711Writer(codec *format.G711, send func(*rtp.Packet) error) (func([]byte) error, error) {
	enc, err := codec.CreateEncoder()
	if err != nil {
		return nil, media.ErrFormat
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	timestamp := binary.BigEndian.Uint32(b[:])
	return func(data []byte) error {
		// 异步 RTP 写入前取得缓冲所有权。每个 G.711 字节对应一个采样点。
		block := append([]byte(nil), data...)
		if codec.MULaw {
			var pcm g711.Alaw
			pcm.Unmarshal(block)
			var err error
			block, err = g711.Mulaw(pcm).Marshal()
			if err != nil {
				return err
			}
		}
		packets, err := enc.Encode(block)
		if err != nil {
			return err
		}
		for _, packet := range packets {
			packet.Timestamp += timestamp
			if err := send(packet); err != nil {
				return err
			}
		}
		timestamp += uint32(len(block))
		return nil
	}, nil
}

func (n *nativeMedia) openMultitrans(ctx context.Context, src string) (func([]byte) error, func(), error) {
	host, user, err := multitransTarget(src)
	if err != nil {
		return nil, nil, err
	}
	conn, err := n.dial(ctx, "tcp", host)
	if err != nil || conn == nil {
		return nil, nil, media.ErrSource
	}
	closeLink := func() { _ = conn.Close() }
	// 主机名只通过已注入的拨号器解析。发送认证前再次核对实际连接的对端。
	if peer, ok := conn.RemoteAddr().(*net.TCPAddr); ok && !allowedMultitransPeer(peer.IP, user) {
		return nil, closeLink, model.ErrUnsupported
	}
	stop := context.AfterFunc(ctx, closeLink)
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	reader := bufio.NewReader(conn)
	target := &base.URL{Scheme: "rtsp", Host: host, Path: "/multitrans"}
	id := uuid.NewString()
	request := func(seq string, sender *auth.Sender, session string) (*base.Response, error) {
		q := &base.Request{Method: "MULTITRANS", URL: target, Header: base.Header{"CSeq": {seq}}}
		if session == "" {
			q.Header["X-Client-UUID"] = base.HeaderValue{id}
			if sender != nil {
				sender.AddAuthorization(q)
			}
		} else {
			q.Header["Session"] = base.HeaderValue{session}
			q.Header["Content-Type"] = base.HeaderValue{"application/json"}
			q.Body = []byte(`{"type":"request","seq":0,"params":{"method":"get","talk":{"mode":"full_duplex"}}}`)
		}
		wire, err := q.Marshal()
		if err != nil {
			return nil, media.ErrSource
		}
		if _, err := conn.Write(wire); err != nil {
			return nil, media.ErrSource
		}
		var res base.Response
		if err := res.Unmarshal(reader); err != nil {
			return nil, media.ErrSource
		}
		return &res, nil
	}
	res, err := request("0", nil, "")
	if err != nil {
		return nil, closeLink, err
	}
	if res.StatusCode == base.StatusUnauthorized {
		if user == nil {
			return nil, closeLink, model.ErrInvalidCredentials
		}
		pass, _ := user.Password()
		sender := auth.Sender{WWWAuth: res.Header["WWW-Authenticate"], User: user.Username(), Pass: pass,
			AllowedMethods: []auth.Method{auth.MethodDigestMD5, auth.MethodDigestSHA256}}
		if sender.Initialize() != nil {
			return nil, closeLink, model.ErrUnsupported
		}
		res, err = request("1", &sender, "")
		if err != nil {
			return nil, closeLink, err
		}
		if res.StatusCode == base.StatusUnauthorized {
			return nil, closeLink, model.ErrInvalidCredentials
		}
	}
	if res.StatusCode != base.StatusOK || len(res.Header["Session"]) != 1 || res.Header["Session"][0] == "" {
		return nil, closeLink, model.ErrUnsupported
	}
	res, err = request("2", nil, res.Header["Session"][0])
	if err != nil || res.StatusCode != base.StatusOK || !multitransTalkAccepted(res.Body) {
		return nil, closeLink, model.ErrUnsupported
	}
	if !stop() || ctx.Err() != nil {
		return nil, closeLink, media.ErrClosed
	}
	_ = conn.SetDeadline(time.Time{})
	write, err := g711Writer(&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}, func(p *rtp.Packet) error {
		raw, err := p.Marshal()
		if err != nil {
			return err
		}
		wire, err := (base.InterleavedFrame{Channel: 1, Payload: raw}).Marshal()
		if err != nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(1500 * time.Millisecond))
		_, err = conn.Write(wire)
		return err
	})
	return write, closeLink, err
}

// 只接受直接状态或与本次 seq=0 对应的响应封装，不从任意子对象中查找成功码。
func multitransTalkAccepted(raw []byte) bool {
	var reply struct {
		Code   *int   `json:"error_code"`
		Type   string `json:"type"`
		Seq    *int   `json:"seq"`
		Params struct {
			Code *int `json:"error_code"`
		} `json:"params"`
	}
	if json.Unmarshal(raw, &reply) != nil ||
		(reply.Type != "" && reply.Type != "response") ||
		(reply.Seq != nil && *reply.Seq != 0) ||
		(reply.Code != nil && *reply.Code != 0) ||
		(reply.Params.Code != nil && *reply.Params.Code != 0) {
		return false
	}
	return reply.Code != nil || (reply.Type == "response" && reply.Seq != nil && reply.Params.Code != nil)
}
