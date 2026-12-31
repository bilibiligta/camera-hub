package sip

import (
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/ghettovoice/gosip/sip"
	"github.com/mickeyzzc/gb28181-go/manscdp"
	"github.com/mickeyzzc/gb28181-go/platform"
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

// A new UDP source port is common. TCP replies must come from the current
// connection to serve as proof, though unsolicited alarms are still emitted.
func (s *Server) alarmPeer(req sip.Request, owner string) bool {
	dev, ok := s.deviceMgr.Device(owner)
	if !ok || dev.Status.Load() != platform.DeviceOnline {
		return false
	}
	dev.Mu.RLock()
	addr, transport := dev.NetAddr, dev.Transport
	dev.Mu.RUnlock()
	if transport == "tcp" || transport == "tls" {
		return addr == req.Source()
	}
	ip := net.ParseIP(hostOfAddr(addr))
	return ip != nil && ip.Equal(net.ParseIP(hostOfAddr(req.Source())))
}

// RFC 6665 §4.1.3: a terminating NOTIFY ends the lease even if it carries
// no alarm XML. A delayed termination cannot revoke a newer registration.
func (s *Server) endAlarmSubscription(req sip.Request) bool {
	headers := req.GetHeaders("Subscription-State")
	if len(headers) != 1 {
		return false
	}
	state, params, _ := strings.Cut(headers[0].Value(), ";")
	if !strings.EqualFold(strings.TrimSpace(state), "terminated") {
		return false
	}
	from, ok := req.From()
	if !ok || from.Address.User() == nil {
		return false
	}
	owner := from.Address.User().String()
	if _, registered := s.deviceMgr.Device(owner); !registered {
		owner = s.deviceOfChannel(owner)
	}
	id, ok := req.CallID()
	if !ok || !s.alarmPeer(req, owner) {
		return false
	}
	s.subMu.Lock()
	defer s.subMu.Unlock()
	sub := s.subscriptions[owner+"|"+string(manscdp.CmdAlarm)]
	if sub == nil || sub.callID != id.String() || (sub.phase != "subscribed" && sub.phase != "connecting") {
		return false
	}
	sub.phase, sub.detail = "retrying", "设备已终止告警订阅"
	sub.validUntil = time.Time{}
	delay := subRetryDelay
	for _, part := range strings.Split(params, ";") {
		key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "reason":
			switch strings.ToLower(strings.TrimSpace(value)) {
			case "rejected", "noresource":
				sub.refreshAt = time.Time{}
				sub.detail += "，设备重新注册或离线恢复后再试"
				return true
			}
		case "retry-after":
			if seconds, err := strconv.ParseUint(strings.TrimSpace(value), 10, 32); err == nil {
				delay = max(delay, time.Duration(seconds)*time.Second)
			}
		}
	}
	sub.refreshAt = time.Now().Add(delay)
	return true
}

func (s *Server) staleAlarm(req sip.Request, owner, stamp string, received time.Time) bool {
	if !s.alarmPeer(req, owner) {
		return true
	}
	s.subMu.Lock()
	sub := s.subscriptions[owner+"|"+string(manscdp.CmdAlarm)]
	if sub == nil || sub.phase != "subscribed" || !received.Before(sub.validUntil) {
		s.subMu.Unlock()
		return true
	}
	since, callID := sub.validUntil.Add(-sub.expires), sub.callID
	s.subMu.Unlock()
	// Standalone MESSAGE and legacy NOTIFY may use an independent Call-ID.
	if states := req.GetHeaders("Subscription-State"); req.Method() == sip.NOTIFY && len(states) != 0 {
		state, _, _ := strings.Cut(states[0].Value(), ";")
		if id, ok := req.CallID(); !ok || id.String() != callID || len(states) != 1 || !strings.EqualFold(strings.TrimSpace(state), "active") {
			return true
		}
	}
	stamp = strings.TrimSpace(stamp)
	if stamp == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		at, err = time.ParseInLocation("2006-01-02T15:04:05", stamp, time.Local)
	}
	// Device clocks often report whole seconds.
	return err == nil && at.Before(since.Truncate(time.Second))
}
