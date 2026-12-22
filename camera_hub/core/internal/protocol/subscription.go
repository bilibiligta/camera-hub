package protocol

import "sync/atomic"

// 每次订阅使用独立状态，旧连接退出时不会覆盖后继连接的结果。
type subscriptionStatus struct {
	current atomic.Pointer[subscriptionAttempt]
}
type subscriptionAttempt struct {
	phase   atomic.Uint32
	topics  atomic.Pointer[eventTopics]
	queried atomic.Bool
}

const (
	subscribing uint32 = iota
	subscribed
	retrying
	stopped
)

func (s *subscriptionStatus) begin() *subscriptionAttempt {
	a := &subscriptionAttempt{}
	s.current.Store(a)
	return a
}
func (s *subscriptionStatus) EventStatus() string {
	if a := s.current.Load(); a != nil {
		switch a.phase.Load() {
		case subscribing:
			return "connecting"
		case subscribed:
			return "subscribed"
		case retrying:
			return "retrying"
		}
	}
	return "idle"
}
