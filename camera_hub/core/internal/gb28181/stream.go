package gb28181

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mickeyzzc/gb28181-go/nalutil"
)

// 通道名用于环回 HTTP 路径，不允许路径分隔符。
var streamNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// 短暂断线、切换预览或录像换段时复用同一会话，给 go2rtc 留出连接源的时间。
const mediaIdleGrace = 20 * time.Second

type broadcaster struct {
	mu                   sync.Mutex
	closed               bool
	subscribers          map[chan mediaFrame]chan struct{}
	idleSince            time.Time
	lastVideo            time.Time
	videoType, audioType byte
	audioConfig          []byte
	audioReady           chan struct{}
	keyframe             mediaFrame
	params               [][]byte
}

func newBroadcaster() *broadcaster {
	return &broadcaster{
		subscribers: make(map[chan mediaFrame]chan struct{}),
		idleSince:   time.Now(),
		audioReady:  make(chan struct{}),
	}
}

// 点流请求先于 HTTP 读者到达。只有显式请求和读者变动可以重置空闲计时，
// 摄像机持续送来的 RTP 以及状态轮询都不代表下游仍需要媒体。
func (b *broadcaster) requested() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.subscribers) == 0 {
		b.idleSince = time.Now()
	}
}

// 与 subscribe 用同一把锁查读者并关闭入口，防止清理检查与新订阅交错。
func (b *broadcaster) retireIfIdle(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || len(b.subscribers) != 0 || now.Sub(b.idleSince) < mediaIdleGrace {
		return false
	}
	b.closed = true
	return true
}

func (b *broadcaster) video(au [][]byte, pts int64, key, hevc bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || len(au) == 0 {
		return
	}
	b.lastVideo = time.Now()
	kind := byte(tsAVC)
	if hevc {
		kind = tsHEVC
	}
	if b.videoType != kind {
		if b.videoType != 0 {
			b.dropReadersLocked()
		}
		b.videoType = kind
		b.params = nil
		b.keyframe = mediaFrame{}
	}
	// 某些摄像头只在开流时发一次 SPS/PPS，后来的观看者也必须能解码。
	if nalutil.HasCompleteParamSets(au, hevc) {
		var vps, sps, pps []byte
		if hevc {
			vps, sps, pps = nalutil.ExtractParamSetsH265(au)
		} else {
			sps, pps = nalutil.ExtractParamSetsH264(au)
		}
		b.params = [][]byte{append([]byte(nil), vps...), append([]byte(nil), sps...), append([]byte(nil), pps...)}
	} else if key && len(b.params) > 0 {
		au = append(b.params, au...)
	}
	if !key && len(b.subscribers) == 0 {
		return
	}
	f := mediaFrame{data: annexB(au), pts: pts, key: key}
	if key {
		b.keyframe = f
	}
	b.publishLocked(f)
}

func (b *broadcaster) audio(codec string, data, config []byte, pts int64, _ int) {
	kind, payload := audioPayload(codec, data, config)
	if kind == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if b.audioType == 0 {
		close(b.audioReady)
	} else if b.audioType != kind || (kind == tsAAC && !bytes.Equal(b.audioConfig, config)) {
		b.dropReadersLocked()
	}
	b.audioType = kind
	if kind == tsAAC && len(config) >= 2 && len(config) <= 64 {
		b.audioConfig = append(b.audioConfig[:0], config...)
	}
	b.publishLocked(mediaFrame{data: payload, pts: pts, audio: true})
}

// 网络慢时丢最旧的帧，RTP 回调不能等待 HTTP 客户端。
func (b *broadcaster) publishLocked(f mediaFrame) {
	for ch := range b.subscribers {
		select {
		case ch <- f:
		default:
			select {
			case <-ch:
			default:
			}
			ch <- f // 锁内只有当前生产者可写。
		}
	}
}

func (b *broadcaster) subscribe() (<-chan mediaFrame, func()) {
	ch, _, cancel := b.subscribeFrames()
	return ch, cancel
}

// A closed buffered frame channel can still yield old packets. Signal the
// end separately so native readers can stop without draining the queue.
func (b *broadcaster) subscribeFrames() (<-chan mediaFrame, <-chan struct{}, func()) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, nil, nil
	}
	ch := make(chan mediaFrame, 64)
	if b.keyframe.key {
		ch <- b.keyframe
	}
	done := make(chan struct{})
	b.subscribers[ch] = done
	b.mu.Unlock()
	return ch, done, func() {
		b.mu.Lock()
		if _, ok := b.subscribers[ch]; ok {
			delete(b.subscribers, ch)
			close(done)
			close(ch)
			if len(b.subscribers) == 0 {
				b.idleSince = time.Now()
			}
		}
		b.mu.Unlock()
	}
}

func (b *broadcaster) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	b.dropReadersLocked()
}

// 已交给下游的 SDP 和 RTP 打包器不能就地切换编码。只断开旧读者，
// 保留同一个国标接收器，新读者使用最新轨道重建媒体描述。
func (b *broadcaster) dropReadersLocked() {
	if len(b.subscribers) != 0 {
		b.idleSince = time.Now()
	}
	for ch, done := range b.subscribers {
		delete(b.subscribers, ch)
		close(done)
		close(ch)
	}
}

type mediaSource struct {
	listen    string
	mu        sync.Mutex
	server    *http.Server
	serveDone chan struct{}
	addr      string
	streams   map[string]*broadcaster
}

func newMediaSource(listen string) *mediaSource {
	return &mediaSource{listen: listen, streams: make(map[string]*broadcaster)}
}

func (s *mediaSource) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.server != nil {
		return nil
	}
	listener, err := net.Listen("tcp", s.listen)
	if err != nil {
		return fmt.Errorf("启动国标本地视频源失败，请检查环回地址和端口占用")
	}
	if !listener.Addr().(*net.TCPAddr).IP.IsLoopback() {
		_ = listener.Close()
		return fmt.Errorf("国标本地媒体源只允许环回地址")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /gb28181/stream/", s.handleStream)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	s.server = server
	s.addr = listener.Addr().String()
	done := make(chan struct{})
	s.serveDone = done
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	return nil
}

func (s *mediaSource) close() error {
	s.mu.Lock()
	server, done := s.server, s.serveDone
	s.server, s.serveDone = nil, nil
	for name, b := range s.streams {
		delete(s.streams, name)
		b.close()
	}
	s.mu.Unlock()
	if server == nil {
		return nil
	}
	// 端口冲突可能在 Serve() 注册监听器前触发回滚。此时 Shutdown
	// 会立即返回，仍需等 Serve 退出并关闭监听器才可重试。
	defer func() { <-done }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close()
		return err
	}
	return nil
}

func (s *mediaSource) ensure(name string) *broadcaster {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streams[name] == nil {
		s.streams[name] = newBroadcaster()
	}
	return s.streams[name]
}

func (s *mediaSource) remove(name string) {
	s.mu.Lock()
	b := s.streams[name]
	delete(s.streams, name)
	s.mu.Unlock()
	if b != nil {
		b.close()
	}
}

func (s *mediaSource) url(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return "http://" + s.addr + "/gb28181/stream/" + name + ".ts"
}

func (s *mediaSource) handleStream(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/gb28181/stream/")
	name, ok := strings.CutSuffix(rest, ".ts")
	if !ok || !streamNamePattern.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	b := s.streams[name]
	s.mu.Unlock()
	if b == nil {
		http.NotFound(w, r)
		return
	}
	frames, cancel := b.subscribe()
	if frames == nil {
		http.NotFound(w, r)
		return
	}
	defer cancel()

	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	if rc.Flush() != nil {
		return
	}
	var mux tsMux
	idle := time.NewTimer(12 * time.Second)
	defer idle.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-idle.C:
			return
		case f, alive := <-frames:
			if !alive {
				return
			}
			if mux.videoType == 0 {
				if !f.key {
					continue
				}
				// PS 的首帧视频通常先于同一包中的音频回调，等短暂探测期再写第一张 PMT。
				select {
				case <-r.Context().Done():
					return
				case <-b.audioReady:
				case <-time.After(350 * time.Millisecond):
				}
				b.mu.Lock()
				mux.videoType, mux.audioType = b.videoType, b.audioType
				b.mu.Unlock()
			}
			if f.audio && mux.audioType == 0 {
				continue
			}
			if !f.audio {
				idle.Reset(12 * time.Second)
			}
			_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := w.Write(mux.packetize(f)); err != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		}
	}
}

func annexB(au [][]byte) []byte {
	var size int
	for _, nalu := range au {
		if len(nalu) > 0 {
			size += 4 + len(nalu)
		}
	}
	out := make([]byte, 0, size)
	for _, nalu := range au {
		if len(nalu) == 0 {
			continue
		}
		out = append(out, 0, 0, 0, 1)
		out = append(out, nalu...)
	}
	return out
}
