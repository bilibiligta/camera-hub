package platform

import (
	"context"
	"sync"
)

// ChannelLocks serializes operations per channel. Only held keys are retained.
// Release wakes waiters without leaving a goroutine behind on cancellation.
type ChannelLocks struct {
	held sync.Map // channel ID -> chan struct{}
}

func (l *ChannelLocks) Lock(ctx context.Context, id string) error {
	done := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		prev, busy := l.held.LoadOrStore(id, done)
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-prev.(chan struct{}):
		}
	}
}

func (l *ChannelLocks) TryLock(id string) bool {
	_, busy := l.held.LoadOrStore(id, make(chan struct{}))
	return !busy
}

func (l *ChannelLocks) Unlock(id string) {
	done, _ := l.held.LoadAndDelete(id)
	close(done.(chan struct{}))
}
