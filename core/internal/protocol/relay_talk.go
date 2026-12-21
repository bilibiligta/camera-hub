package protocol

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"math/bits"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
)

// RelayTalk 将经过控制器授权的 8 kHz 单声道 G.711 A-law 帧交给同机 go2rtc。
// 临时 HTTP 源仅在按住对讲期间存在，只允许一个本地读取者，不保存音频。
type RelayTalk struct {
	client           *Go2RTCClient
	xiaomi           bool
	separateSource   func(context.Context) (string, error)
	multitransSource func(context.Context) (string, error)
	streamID         string
	mu               sync.Mutex
	active           *relaySession
}

type relaySession struct {
	ctx       context.Context
	cancel    context.CancelFunc
	path      string
	claimed   atomic.Bool
	connected chan struct{}
	ready     chan struct{}
	frames    chan relayFrame
	idle      time.Duration
	codec     string
}

type relayFrame struct {
	data    []byte
	written chan error
}

func NewRelayTalk(client *Go2RTCClient, streamID string) *RelayTalk {
	return &RelayTalk{client: client, streamID: streamID}
}

// Talk(false) 即使调用者已取消也必须释放链路，并可中断正在协商的 Talk(true)。
func (t *RelayTalk) Talk(ctx context.Context, on bool) error {
	if !on {
		t.mu.Lock()
		if t.active != nil {
			t.active.cancel()
			t.active = nil
		}
		t.mu.Unlock()
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.client == nil || t.client.HTTP == nil || t.streamID == "" {
		diagnostics.Record("talk", "error", "本地媒体服务未配置")
		return model.ErrUnsupported
	}
	base, err := url.Parse(t.client.BaseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.RawQuery != "" || base.Fragment != "" ||
		(!strings.EqualFold(base.Hostname(), "localhost") && !net.ParseIP(base.Hostname()).IsLoopback()) {
		diagnostics.Record("talk", "error", "本地媒体服务地址不允许用于对讲")
		return model.ErrUnsupported
	}
	t.mu.Lock()
	if t.active != nil && t.active.ctx.Err() == nil {
		t.mu.Unlock()
		return model.ErrConflict
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		diagnostics.Record("talk", "error", "创建本地对讲音频通道失败")
		t.mu.Unlock()
		return errors.New("无法创建本地对讲音频通道")
	}
	// 会话跨多个音频上传请求，不能绑定到启动请求的生命周期。
	sessionCtx, cancel := context.WithCancel(context.Background())
	session := &relaySession{
		ctx: sessionCtx, cancel: cancel, path: "/" + rand.Text(),
		connected: make(chan struct{}), ready: make(chan struct{}),
		frames: make(chan relayFrame), idle: 6 * time.Second,
	}
	t.active = session
	t.mu.Unlock()

	startCtx, finish := context.WithTimeout(ctx, 8*time.Second)
	defer finish()
	stop := context.AfterFunc(sessionCtx, finish)
	defer stop()
	target := t.streamID
	switch {
	case t.multitransSource != nil:
		target, err = t.registerMultitrans(startCtx, sessionCtx)
		session.codec = "pcma/8000"
	case t.separateSource != nil && ctx.Value(model.TalkModeKey{}) == model.TalkSeparate:
		var source string
		source, err = t.separateSource(startCtx)
		if err == nil {
			target, err = t.registerVoiceSource(startCtx, sessionCtx, source)
		}
		if err == nil {
			probe, done := context.WithTimeout(startCtx, 3*time.Second)
			session.codec, _ = NewRelayTalk(t.client, target).backchannelCodec(probe)
			done()
			err = startCtx.Err()
		}
	case t.xiaomi:
		session.codec, err = t.backchannelCodec(startCtx)
	default:
		// 按中继报告选择编码。老中继没有媒体描述时交由其协商 PCMU。
		probeCtx, endProbe := context.WithTimeout(startCtx, 3*time.Second)
		session.codec, _ = t.backchannelCodec(probeCtx)
		endProbe()
		err = startCtx.Err()
	}
	if err != nil {
		diagnostics.Record("talk", "error", "准备对讲媒体失败: "+err.Error())
		cancel()
		_ = listener.Close()
		return err
	}
	server := &http.Server{Handler: session, ReadHeaderTimeout: 3 * time.Second, MaxHeaderBytes: 4096}
	context.AfterFunc(sessionCtx, func() { _ = server.Close() })
	go func() {
		_ = server.Serve(listener)
		cancel()
	}()

	source := "http://" + listener.Addr().String() + session.path
	if err := t.play(startCtx, target, source); err != nil {
		diagnostics.Record("talk", "error", "go2rtc 建立对讲中继失败: "+err.Error())
		cancel()
		return err
	}
	// go2rtc 的 Play 在返回成功前必须已打开 HTTP 源且完成对讲媒体协商。
	select {
	case <-session.connected:
		if startCtx.Err() != nil || sessionCtx.Err() != nil {
			cancel()
			return model.ErrDisabled
		}
		close(session.ready)
		return nil
	default:
		diagnostics.Record("talk", "error", "go2rtc 未连接到对讲音频源")
		cancel()
		return model.ErrUnsupported
	}
}

func (t *RelayTalk) play(ctx context.Context, target, source string) error {
	query := url.Values{"dst": {target}, "src": {source}}
	endpoint := strings.TrimRight(t.client.BaseURL, "/") + "/api/streams?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return errors.New("构造本地对讲请求失败")
	}
	client := *t.client.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("连接本地 go2rtc 对讲服务失败")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		diagnostics.Record("talk", "error", "go2rtc 对讲中继返回 HTTP "+strconv.Itoa(resp.StatusCode))
		return model.ErrUnsupported
	}
	return nil
}

func (s *relaySession) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.EscapedPath() != s.path || r.URL.RawQuery != "" ||
		s.ctx.Err() != nil || !s.claimed.CompareAndSwap(false, true) {
		http.NotFound(w, r)
		return
	}
	defer s.cancel()
	w.Header().Set("Cache-Control", "no-store")
	output := relayHTTPWriter{w, http.NewResponseController(w)}
	var writer io.Writer = output
	switch s.codec {
	case "pcma/8000":
		w.Header().Set("Content-Type", "audio/wav")
		if _, err := output.Write(alawWAVHeader()); err != nil {
			return
		}
	case "pcma/16000", "opus/48000/2":
		w.Header().Set("Content-Type", "application/octet-stream")
		input, release, err := s.startXiaomiEncoder(output)
		if err != nil {
			http.Error(w, "audio encoder unavailable", http.StatusServiceUnavailable)
			return
		}
		defer release()
		writer = input
	default:
		w.Header().Set("Content-Type", "audio/basic")
		if err := output.controller.Flush(); err != nil {
			return
		}
	}
	close(s.connected)
	select {
	case <-s.ctx.Done():
		return
	case <-r.Context().Done():
		return
	case <-s.ready:
	}
	idle := time.NewTimer(s.idle)
	defer idle.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-r.Context().Done():
			return
		case <-idle.C:
			return
		case frame := <-s.frames:
			if s.ctx.Err() != nil {
				return
			}
			_, err := writer.Write(frame.data)
			frame.written <- err
			if err != nil {
				return
			}
			idle.Reset(s.idle)
		}
	}
}

// WriteTalkAudio 同步写出，无积压队列。失去接收方时丢弃剩余帧并释放本机端口。
func (t *RelayTalk) WriteTalkAudio(ctx context.Context, alaw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(alaw) == 0 || len(alaw) > 8000 {
		return errors.New("对讲音频帧长度无效")
	}
	t.mu.Lock()
	session := t.active
	t.mu.Unlock()
	if session == nil || session.ctx.Err() != nil {
		return model.ErrDisabled
	}
	select {
	case <-session.ready:
	default:
		return model.ErrDisabled
	}
	frame := relayFrame{data: make([]byte, len(alaw)), written: make(chan error, 1)}
	if session.codec != "" {
		copy(frame.data, alaw)
	} else {
		for i, sample := range alaw {
			frame.data[i] = alawToMuLaw(sample)
		}
	}
	writeCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	select {
	case <-writeCtx.Done():
		session.cancel()
		return writeCtx.Err()
	case <-session.ctx.Done():
		return model.ErrDisabled
	case session.frames <- frame:
	}
	select {
	case <-writeCtx.Done():
		session.cancel()
		return writeCtx.Err()
	case <-session.ctx.Done():
		return model.ErrDisabled
	case err := <-frame.written:
		if err != nil {
			return errors.New("本地对讲通道已断开")
		}
		return nil
	}
}

// 两种 G.711 编码共用 8 kHz 采样率，解出幅度后按 μ-law 重新量化。
func alawToMuLaw(value byte) byte {
	a := value ^ 0x55
	magnitude := (int(a&0x0f) << 4) + 8
	if segment := (a >> 4) & 7; segment > 0 {
		magnitude = (magnitude + 256) << (segment - 1)
	}
	magnitude += 132
	exponent := bits.Len(uint(magnitude)) - 8
	mantissa := (magnitude >> (exponent + 3)) & 15
	return (a & 0x80) | (0x7f ^ byte((exponent<<4)|mantissa))
}

type relayHTTPWriter struct {
	writer     http.ResponseWriter
	controller *http.ResponseController
}

func (out relayHTTPWriter) Write(data []byte) (int, error) {
	_ = out.controller.SetWriteDeadline(time.Now().Add(time.Second))
	defer out.controller.SetWriteDeadline(time.Time{})
	n, err := out.writer.Write(data)
	if err == nil {
		err = out.controller.Flush()
	}
	return n, err
}
