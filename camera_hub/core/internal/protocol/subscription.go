package protocol

import "sync/atomic"

// 每次订阅使用独立状态，旧连接退出时不会覆盖后继连接的结果。
type subscriptionStatus struct {
	current atomic.Pointer[subscriptionAttempt]
}
type subscriptionAttempt struct {
	failure atomic.Pointer[string]
	phase   atomic.Uint32
	epoch   atomic.Uint64
	topics  atomic.Pointer[eventTopics]
	queried atomic.Bool
}

// 只允许适配器写入固定阶段说明，不携带原始报文或设备地址。
func (s *subscriptionStatus) EventFailure() string {
	if a := s.current.Load(); a != nil && a.phase.Load() == retrying {
		if v := a.failure.Load(); v != nil {
			return *v
		}
	}
	return ""
}

// EventEpoch 在同一事件通道内部重建订阅时变化，供本地补充分析撤销旧证据。
func (s *subscriptionStatus) EventEpoch() uint64 {
	if a := s.current.Load(); a != nil {
		return a.epoch.Load()
	}
	return 0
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
