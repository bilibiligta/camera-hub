package protocol

import "sync"

// TranscodeLimiter 限制同时启用的 H.265->H.264 转码路数。
// J3455 硬转码能力约 1–2 路，额度用尽后新流回退为不转码（H.265 直出），
// 避免 CPU 打满导致全部摄像头卡顿。
type TranscodeLimiter struct {
	mu     sync.Mutex
	slots  chan struct{}
	used   int
}

// NewTranscodeLimiter 构造转码额度管理器。max <= 0 时视为 1。
func NewTranscodeLimiter(max int) *TranscodeLimiter {
	if max <= 0 {
		max = 1
	}
	return &TranscodeLimiter{slots: make(chan struct{}, max)}
}

// TryAcquire 尝试占用一个转码额度；额度用尽返回 false。
func (l *TranscodeLimiter) TryAcquire() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case l.slots <- struct{}{}:
		l.used++
		return true
	default:
		return false
	}
}

// Release 归还一个转码额度。
func (l *TranscodeLimiter) Release() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-l.slots:
		if l.used > 0 {
			l.used--
		}
	default:
	}
}

// Used 返回已占用额度，供状态接口展示。
func (l *TranscodeLimiter) Used() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.used
}
