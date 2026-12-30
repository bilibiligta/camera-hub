package sip

import (
	"time"

	"github.com/mickeyzzc/gb28181-go/manscdp"
)

// AlarmAcceptedAt identifies one successful transaction, never an outstanding
// request or a previous registration. No network request is made.
func (s *Server) AlarmAcceptedAt(deviceID string) time.Time {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	sub := s.subscriptions[deviceID+"|"+string(manscdp.CmdAlarm)]
	if sub == nil || sub.phase != "subscribed" || !time.Now().Before(sub.validUntil) {
		return time.Time{}
	}
	return sub.validUntil.Add(-sub.expires)
}
