package gb28181

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// streamNamePattern 限制流名称只允许国标编号、字母数字、下划线与连字符。
// 这是路径穿越防护：流名直接出现在本地 HTTP 源路径里。
var streamNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// h264Broadcaster 为一个通道 fan-out H.264 Annex-B 字节流。
// 慢消费者采用"丢弃最旧帧"策略，保证实时性优先，且不阻塞 RTP 接收路径。
type h264Broadcaster struct {
	mu          sync.Mutex
	subscribers map[chan []byte]struct{}
	keyframe    []byte // 最近一个 IDR 访问单元（含 SPS/PPS），供新订阅者立即起播
}

// newH264Broadcaster 构造空广播器。
func newH264Broadcaster() *h264Broadcaster {
	return &h264Broadcaster{subscribers: make(map[chan []byte]struct{})}
}

// publish 把一个访问单元广播给所有订阅者。
func (b *h264Broadcaster) publish(data []byte, isIDR bool) {
	if len(data) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if isIDR {
		b.keyframe = append([]byte(nil), data...)
	}
	for ch := range b.subscribers {
		// 队列满时丢弃最旧帧，再尝试投递最新帧。
		select {
		case ch <- data:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- data:
			default:
			}
		}
	}
}

// subscribe 返回新订阅通道与取消函数。
func (b *h264Broadcaster) subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 32)
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subscribers, ch)
			b.mu.Unlock()
			close(ch)
		})
	}
	b.mu.Lock()
	if len(b.keyframe) > 0 {
		ch <- b.keyframe
	}
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()
	return ch, cancel
}

// h264Source 在环回口提供未经鉴权的 H.264 Annex-B HTTP 源，
// 由 go2rtc 的 http 源（format.Open 通过 Annex-B 起始码自动识别）消费。
// 安全约束：只监听环回地址，禁止把裸视频流暴露到局域网。
type h264Source struct {
	listen string

	mu      sync.Mutex
	server  *http.Server
	addr    string // 实际监听地址（端口为 0 时由系统分配）
	streams map[string]*h264Broadcaster
	lastErr string
}

// newH264Source 构造本地 H264 源。
func newH264Source(listen string) *h264Source {
	return &h264Source{listen: listen, streams: make(map[string]*h264Broadcaster)}
}

// start 绑定并启动 HTTP 源服务。
func (s *h264Source) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.server != nil {
		return nil
	}
	listener, err := net.Listen("tcp", s.listen)
	if err != nil {
		return fmt.Errorf("启动国标本地视频源失败: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/gb28181/stream/", s.handleStream)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	s.server = server
	s.addr = listener.Addr().String()
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			s.mu.Lock()
			s.lastErr = err.Error()
			s.mu.Unlock()
		}
	}()
	return nil
}

// close 停止本地视频源服务并清空订阅者。
func (s *h264Source) close() error {
	s.mu.Lock()
	server := s.server
	s.server = nil
	broadcasters := make([]*h264Broadcaster, 0, len(s.streams))
	for _, b := range s.streams {
		broadcasters = append(broadcasters, b)
	}
	s.streams = make(map[string]*h264Broadcaster)
	s.mu.Unlock()
	for _, b := range broadcasters {
		b.mu.Lock()
		for ch := range b.subscribers {
			delete(b.subscribers, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
	if server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return server.Shutdown(ctx)
}

// ensure 为通道创建广播器（幂等）。
func (s *h264Source) ensure(name string) {
	s.mu.Lock()
	if _, ok := s.streams[name]; !ok {
		s.streams[name] = newH264Broadcaster()
	}
	s.mu.Unlock()
}

// subscribe 订阅指定通道的 Annex-B 帧，返回通道与取消函数。
func (s *h264Source) subscribe(name string) (<-chan []byte, func()) {
	s.mu.Lock()
	b := s.streams[name]
	s.mu.Unlock()
	if b == nil {
		noop := make(chan []byte)
		close(noop)
		return noop, func() {}
	}
	return b.subscribe()
}

// remove 删除通道广播器，断开所有订阅者。
func (s *h264Source) remove(name string) {
	s.mu.Lock()
	b := s.streams[name]
	delete(s.streams, name)
	s.mu.Unlock()
	if b != nil {
		b.mu.Lock()
		for ch := range b.subscribers {
			delete(b.subscribers, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// publish 向指定通道写入一个访问单元。
func (s *h264Source) publish(name string, au [][]byte, isIDR bool) {
	s.mu.Lock()
	b := s.streams[name]
	s.mu.Unlock()
	if b != nil {
		b.publish(annexB(au), isIDR)
	}
}

// url 返回该通道的本地源地址（不含任何凭据）。
func (s *h264Source) url(name string) string {
	host := s.addr
	if host == "" {
		host = s.listen
	}
	if strings.HasPrefix(host, ":") {
		host = "127.0.0.1" + host
	}
	return "http://" + host + "/gb28181/stream/" + name + ".h264"
}

// handleStream 提供一个长连接的 H.264 Annex-B 字节流。
func (s *h264Source) handleStream(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/gb28181/stream/")
	name := strings.TrimSuffix(rest, ".h264")
	if !streamNamePattern.MatchString(name) {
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
	defer cancel()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case frame, alive := <-frames:
			if !alive {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
	}
}

// annexB 把库侧 NALU 列表拼成 Annex-B 字节流（每个 NALU 前加 4 字节起始码）。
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
