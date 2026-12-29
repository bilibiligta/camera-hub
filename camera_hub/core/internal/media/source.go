// Package media bridges native RTP sources to local consumers and WebRTC.
// The RTSP lifecycle follows gortsplib/v5 examples/proxy (MIT, see third-party notices).
package media

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

type Dial func(context.Context, string, string) (net.Conn, error)
type Sink func(*description.Media, *rtp.Packet)

// Input owns an already negotiated stream. Run returns on disconnect or cancellation.
type Input struct {
	converted bool
	Medias    []*description.Media
	Run       func(context.Context, Sink) error
	Close     func()
}

func (in *Input) release() {
	if in.Close != nil {
		in.Close()
	}
}

var (
	ErrSource = errors.New("设备媒体协商失败，请检查网络、账号权限和编码")
	ErrClosed = errors.New("媒体会话已关闭")
	ErrFormat = errors.New("媒体格式不受支持")
)

func RTSPClient(raw string, dial Dial, backChannel bool) (*gortsplib.Client, *base.URL, error) {
	u, err := base.ParseURL(raw)
	if err != nil || dial == nil || u.Host == "" || (u.Scheme != "rtsp" && u.Scheme != "rtsps") {
		return nil, nil, ErrSource
	}
	tcp := gortsplib.ProtocolTCP
	client := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &tcp, DialContext: dial,
		RequestBackChannels: backChannel, ReadTimeout: 12 * time.Second, WriteTimeout: 8 * time.Second,
		OnDecodeError: func(error) {}, OnPacketsLost: func(uint64) {}, OnTransportSwitch: func(error) {},
	}
	if err := client.Start(); err != nil {
		return nil, nil, ErrSource
	}
	return client, u, nil
}

func PullRTSP(ctx context.Context, raw string, dial Dial) (*Input, error) {
	return PullRTSPAt(ctx, raw, dial, time.Time{})
}

// PullRTSPAt requests ONVIF replay when start is set; a zero value preserves live negotiation.
func PullRTSPAt(ctx context.Context, raw string, dial Dial, start time.Time) (*Input, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, u, err := RTSPClient(raw, dial, false)
	if err != nil {
		return nil, err
	}
	replay := configureReplay(c, start)
	var once sync.Once
	closeClient := func() { once.Do(c.Close) }
	stop := context.AfterFunc(ctx, closeClient)
	defer stop()
	desc, _, err := c.Describe(u)
	if err != nil {
		closeClient()
		return nil, ErrSource
	}
	var selected []*description.Media
	for _, m := range desc.Medias {
		if m.IsBackChannel || (m.Type != description.MediaTypeVideo && m.Type != description.MediaTypeAudio) || len(m.Formats) == 0 {
			continue
		}
		if _, err = c.Setup(desc.BaseURL, m, 0, 0); err != nil {
			if replay != nil && replayError(err) != ErrSource {
				closeClient()
				return nil, replayError(err)
			}
			if m.Type == description.MediaTypeAudio {
				continue
			}
			closeClient()
			return nil, ErrSource
		}
		selected = append(selected, m)
	}
	if len(selected) == 0 {
		closeClient()
		return nil, ErrSource
	}
	var receiver atomic.Pointer[Sink]
	c.OnPacketRTPAny(func(m *description.Media, _ format.Format, p *rtp.Packet) {
		if sink := receiver.Load(); sink != nil {
			(*sink)(m, p)
		}
	})
	if err := playRTSP(c, replay); err != nil {
		closeClient()
		return nil, err
	}
	if !stop() || ctx.Err() != nil {
		closeClient()
		return nil, ErrSource
	}
	return &Input{Medias: selected, Close: closeClient, Run: func(life context.Context, send Sink) error {
		end := context.AfterFunc(life, closeClient)
		defer end()
		receiver.Store(&send)
		defer receiver.Store(nil)
		_ = c.Wait()
		return ErrClosed
	}}, nil
}

// Pool shares a single upstream for each device/profile. The browser request
// owns negotiation only. Recorder and analysis readers outlive that request.
type Pool struct {
	mu      sync.Mutex
	entries map[string]*entry
	closed  bool
}
type entry struct {
	ready       chan struct{}
	cancel      context.CancelFunc
	stream      *Stream
	err         error
	interrupted bool
}
type Opener func(context.Context) (*Input, error)

func (p *Pool) Open(ctx context.Context, key string, open Opener) (*Stream, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrClosed
		}
		if p.entries == nil {
			p.entries = make(map[string]*entry)
		}
		if e := p.entries[key]; e != nil {
			p.mu.Unlock()
			select {
			case <-e.ready:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			// Only the initiating request owned negotiation. A live waiter can
			// become the new owner if that request went away before setup.
			if e.interrupted {
				continue
			}
			if e.err != nil {
				return nil, e.err
			}
			if e.stream.touch() {
				return e.stream, nil
			}
			p.mu.Lock()
			if p.entries[key] == e {
				delete(p.entries, key)
			}
			p.mu.Unlock()
			continue
		}
		owner, cancel := context.WithCancel(context.Background())
		e := &entry{ready: make(chan struct{}), cancel: cancel}
		p.entries[key] = e
		p.mu.Unlock()
		setup, end := context.WithTimeout(ctx, 18*time.Second)
		stop := context.AfterFunc(owner, end)
		// An adapter panic or Goexit unwinds the opening request. Publish a
		// failure to shared readers and Close without swallowing the panic.
		published := false
		defer func() {
			if !published {
				stop()
				end()
				cancel()
				p.finishOpen(key, e, ErrSource)
			}
		}()
		input, err := open(setup)
		e.interrupted = ctx.Err() != nil
		if err == nil && setup.Err() != nil {
			err = setup.Err()
		}
		stop()
		end()
		if err == nil && (input == nil || input.Run == nil || len(input.Medias) == 0) {
			err = ErrSource
		}
		if err == nil {
			e.stream, err = newStream(owner, input)
		}
		if err != nil {
			cancel()
			if input != nil {
				input.release()
			}
		}
		p.finishOpen(key, e, err)
		published = true
		if err != nil {
			return nil, err
		}
		go func() {
			<-e.stream.Done()
			cancel()
			p.mu.Lock()
			if p.entries[key] == e {
				delete(p.entries, key)
			}
			p.mu.Unlock()
		}()
		if !e.stream.touch() {
			return nil, ErrClosed
		}
		return e.stream, nil
	}
}

func (p *Pool) finishOpen(key string, e *entry, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e.err = err
	if err != nil && p.entries[key] == e {
		delete(p.entries, key)
	}
	close(e.ready)
}

func (p *Pool) Close() {
	p.mu.Lock()
	p.closed = true
	entries := p.entries
	p.entries = nil
	p.mu.Unlock()
	for _, e := range entries {
		e.cancel()
	}
	for _, e := range entries {
		<-e.ready
		if e.stream != nil {
			<-e.stream.Done()
		}
	}
}

type Stream struct {
	variants    Pool
	lastVideo   atomic.Int64
	expectVideo bool
	started     time.Time
	life        context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	server      *gortsplib.Server
	rtsp        *gortsplib.ServerStream
	path, addr  string
	input       *Input
	mu          sync.Mutex
	readers     map[*gortsplib.ServerSession]bool
	sinks       map[uint64]Sink
	fanout      atomic.Pointer[destinations]
	next        uint64
	last        time.Time
}

type destinations struct {
	local bool
	sinks []Sink
}

// 订阅关系变化时才复制分发表。热路径不持锁，不为每个 RTP 包分配切片。
func (s *Stream) updateFanoutLocked() {
	if len(s.readers)+len(s.sinks) == 0 {
		s.fanout.Store(nil)
		return
	}
	targets := &destinations{local: len(s.readers) > 0, sinks: make([]Sink, 0, len(s.sinks))}
	for _, sink := range s.sinks {
		targets.sinks = append(targets.sinks, sink)
	}
	s.fanout.Store(targets)
}

func newStream(parent context.Context, input *Input) (*Stream, error) {
	life, cancel := context.WithCancel(parent)
	s := &Stream{life: life, cancel: cancel, done: make(chan struct{}), input: input, path: rand.Text(),
		readers: map[*gortsplib.ServerSession]bool{}, sinks: map[uint64]Sink{}, last: time.Now()}
	s.started = s.last
	for _, m := range input.Medias {
		if m.Type == description.MediaTypeVideo {
			s.expectVideo = true
		}
	}
	s.server = &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: s,
		Listen: func(_, address string) (net.Listener, error) {
			l, err := net.Listen("tcp4", address)
			if err == nil {
				s.addr = l.Addr().String()
			}
			return l, err
		}}
	if err := s.server.Start(); err != nil {
		cancel()
		return nil, ErrSource
	}
	s.rtsp = &gortsplib.ServerStream{Server: s.server, Desc: &description.Session{Medias: input.Medias}}
	if err := s.rtsp.Initialize(); err != nil {
		cancel()
		s.server.Close()
		return nil, ErrSource
	}
	go s.run()
	return s, nil
}

func (s *Stream) run() {
	defer close(s.done)
	defer s.server.Close()
	defer s.rtsp.Close()
	defer s.variants.Close()
	defer s.input.release()
	defer s.cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_ = s.input.Run(s.life, s.publish)
	}()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.life.Done():
			<-finished
			return
		case <-finished:
			return
		case now := <-tick.C:
			// Some devices keep audio and RTSP keepalives alive while video
			// has frozen. End the stream so existing consumers can reconnect.
			if s.videoStalled(now) {
				s.cancel()
			}
			s.mu.Lock()
			if len(s.sinks) == 0 && len(s.readers) == 0 && now.Sub(s.last) >= 15*time.Second {
				s.cancel()
			}
			s.mu.Unlock()
		}
	}
}

func (s *Stream) LocalURL() string      { return "rtsp://" + s.addr + "/" + s.path }
func (s *Stream) Done() <-chan struct{} { return s.done }
func (s *Stream) Readers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.readers) + len(s.sinks)
}
func (s *Stream) touch() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = time.Now()
	return s.life.Err() == nil
}
func (s *Stream) Subscribe(sink Sink) func() {
	s.mu.Lock()
	s.next++
	id := s.next
	s.sinks[id] = sink
	s.updateFanoutLocked()
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.sinks, id)
		s.updateFanoutLocked()
		s.last = time.Now()
		if s.input.converted && len(s.sinks) == 0 && len(s.readers) == 0 {
			// 转码仅供观看，不与录像/分析共享。给快速切换留出短暂的重新挂接时间。
			idleSince := s.last
			time.AfterFunc(300*time.Millisecond, func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				if s.last == idleSince && len(s.sinks) == 0 && len(s.readers) == 0 {
					s.cancel()
				}
			})
		}
		s.mu.Unlock()
	}
}

func (s *Stream) publish(m *description.Media, p *rtp.Packet) {
	if m != nil && m.Type == description.MediaTypeVideo && p != nil && len(p.Payload) > 0 {
		s.lastVideo.Store(time.Now().UnixNano())
	}
	targets := s.fanout.Load()
	if targets == nil || s.life.Err() != nil {
		return
	}
	if targets.local {
		_ = s.rtsp.WritePacketRTP(m, p)
	}
	for _, fn := range targets.sinks {
		fn(m, p)
	}
}

func (s *Stream) videoStalled(now time.Time) bool {
	if !s.expectVideo {
		return false
	}
	if t := s.lastVideo.Load(); t != 0 {
		return now.Sub(time.Unix(0, t)) > 15*time.Second
	}
	return now.Sub(s.started) > 20*time.Second
}

// Stats 只读当前状态，不续租、不点流。未收到视频包不能报告画面已到达。
func (p *Pool) Stats() (inputs, readers int, video bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.entries {
		select {
		case <-e.ready:
		default:
			continue
		}
		if e.err != nil || e.stream == nil || e.stream.life.Err() != nil {
			continue
		}
		inputs++
		readers += e.stream.Readers()
		video = video || (e.stream.lastVideo.Load() != 0 && !e.stream.videoStalled(time.Now()))
	}
	return
}

func (s *Stream) serve(path string) (*base.Response, *gortsplib.ServerStream, error) {
	if path != "/"+s.path || !s.touch() {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, s.rtsp, nil
}
func (s *Stream) OnDescribe(c *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return s.serve(c.Path)
}
func (s *Stream) OnSetup(c *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return s.serve(c.Path)
}
func (s *Stream) OnPlay(c *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	s.mu.Lock()
	s.readers[c.Session] = true
	s.updateFanoutLocked()
	s.mu.Unlock()
	return &base.Response{StatusCode: base.StatusOK}, nil
}
func (s *Stream) OnSessionClose(c *gortsplib.ServerHandlerOnSessionCloseCtx) {
	s.mu.Lock()
	delete(s.readers, c.Session)
	s.updateFanoutLocked()
	s.last = time.Now()
	s.mu.Unlock()
}
func (s *Stream) OnDecodeError(*gortsplib.ServerHandlerOnDecodeErrorCtx)           {}
func (s *Stream) OnStreamWriteError(*gortsplib.ServerHandlerOnStreamWriteErrorCtx) {}
