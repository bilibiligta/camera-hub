package control

import "sync"

// ControlLock 是云台与对讲共享的单一控制权互斥锁。
// Web UI、REST API、定时任务等所有控制源都必须先获取它；冲突时直接拒绝，不排队堆积。
type ControlLock struct {
	mu      sync.Mutex
	group   sync.Mutex
	owner   string
	members map[string]bool
}

// TryAcquire 尝试获取控制权，获取不到立即返回 false（冲突拒绝，避免指令堆积）。
func (l *ControlLock) TryAcquire() bool {
	return l.mu.TryLock()
}

// Release 释放控制权。
func (l *ControlLock) Release() {
	l.mu.Unlock()
}

// One broadcast owner holds the control lock until every device finishes teardown.
func (l *ControlLock) acquireTalk(id, owner string, broadcast bool) bool {
	if !broadcast {
		return l.TryAcquire()
	}
	l.group.Lock()
	defer l.group.Unlock()
	if len(l.members) == 0 {
		if !l.TryAcquire() {
			return false
		}
		l.owner = owner
		l.members = make(map[string]bool)
	}
	if l.owner != owner || l.members[id] {
		return false
	}
	l.members[id] = true
	return true
}

func (l *ControlLock) releaseTalk(id string, broadcast bool) {
	if !broadcast {
		l.Release()
		return
	}
	l.group.Lock()
	defer l.group.Unlock()
	delete(l.members, id)
	if len(l.members) == 0 {
		l.owner = ""
		l.Release()
	}
}
