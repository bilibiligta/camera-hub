package control

import "sync"

// ControlLock 是云台与对讲共享的单一控制权互斥锁。
// Web UI、REST API、定时任务等所有控制源都必须先获取它；冲突时直接拒绝，不排队堆积。
type ControlLock struct {
	mu sync.Mutex
}

// TryAcquire 尝试获取控制权，获取不到立即返回 false（冲突拒绝，避免指令堆积）。
func (l *ControlLock) TryAcquire() bool {
	return l.mu.TryLock()
}

// Release 释放控制权。
func (l *ControlLock) Release() {
	l.mu.Unlock()
}
