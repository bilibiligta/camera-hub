package sip

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ghettovoice/gosip/sip"
	"github.com/mickeyzzc/gb28181-go/manscdp"
	"github.com/mickeyzzc/gb28181-go/platform"
)

func TestSubscriptionFromHost(t *testing.T) {
	const host = "localhost"
	const domain = "3402000000"
	if subscriptionFromHost(manscdp.CmdAlarm, domain, host) != domain ||
		subscriptionFromHost(manscdp.CmdCatalog, domain, host) != host ||
		subscriptionFromHost(manscdp.CmdAlarm, "custom@abc", host) != host ||
		subscriptionFromHost(manscdp.CmdAlarm, "123", host) != host {
		t.Fatal("unexpected subscription identity domain")
	}
}

func TestAlarmRejectionHints(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    sip.StatusCode
		headers []string
		want    string
	}{
		{"plain", 403, nil, "设备拒绝告警订阅（SIP 403），设备重新注册或离线恢复后再试"},
		{"forbiddenChallenge", 403, []string{"WWW-Authenticate"}, "设备拒绝告警订阅（SIP 403），应答含认证挑战"},
		{"forbiddenProxy", 403, []string{"Proxy-Authenticate"}, "设备拒绝告警订阅（SIP 403），应答含认证挑战"},
		{"forbiddenMinimum", 403, []string{"Min-Expires"}, "设备拒绝告警订阅（SIP 403），应答含最短订阅期限"},
		{"temporary", 503, nil, "设备拒绝告警订阅（SIP 503）"},
		{"challenge", 401, []string{"www-authenticate"}, "设备拒绝告警订阅（SIP 401），应答含认证挑战"},
		{"proxy", 407, []string{"Proxy-Authenticate"}, "设备拒绝告警订阅（SIP 407），应答含认证挑战"},
		{"minimum", 423, []string{"Min-Expires"}, "设备拒绝告警订阅（SIP 423），应答含最短订阅期限"},
		{"both", 403, []string{"WWW-Authenticate", "Proxy-Authenticate", "MIN-EXPIRES"}, "设备拒绝告警订阅（SIP 403），应答含认证挑战，应答含最短订阅期限"},
		{"success", 200, []string{"WWW-Authenticate", "Min-Expires"}, "设备已接受告警订阅（SIP 200）"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sub := &gbSubscription{subject: manscdp.CmdAlarm, deviceID: "local", phase: "connecting", expires: time.Hour}
			s := &Server{cfg: Config{Enabled: true}, subscriptions: map[string]*gbSubscription{"local|Alarm": sub}}
			resp := sip.NewResponse("", "SIP/2.0", tc.code, "private-reason", nil, "private-body", nil)
			for _, name := range append(tc.headers, "X-Untrusted") {
				resp.AppendHeader(&sip.GenericHeader{HeaderName: name, Contents: "private-value\r\nMin-Expires: 12345"})
			}
			s.finishSubscription(sub, resp, "")
			phase, detail := s.AlarmSubscription("local")
			if detail != tc.want || (tc.code != 200 && phase != "retrying") {
				t.Fatal("unexpected or unsafe subscription diagnostic")
			}
			if sub.refreshAt.IsZero() != (tc.code == 403 && len(tc.headers) == 0) {
				t.Fatal("unexpected retry policy")
			}
		})
	}
}

func TestAlarmForbiddenWaitsForReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		devices := platform.NewDeviceManager(time.Hour)
		devices.Register(&platform.Device{ID: "local", NetAddr: "127.0.0.1:5060"})
		sub := &gbSubscription{subject: manscdp.CmdAlarm, deviceID: "local", phase: "connecting", retired: make(chan struct{})}
		s := &Server{cfg: Config{Enabled: true}, deviceMgr: devices, subscriptions: map[string]*gbSubscription{"local|Alarm": sub}}
		s.finishSubscription(sub, sip.NewResponse("", "SIP/2.0", 403, "", nil, "", nil), "")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.subscribeLoop(ctx)
		synctest.Wait()
		time.Sleep(3 * subRetryDelay)
		synctest.Wait()
		if s.subscriptions["local|Alarm"] != sub || !s.AlarmAcceptedAt("local").IsZero() {
			t.Fatal("forbidden subscription was retried or granted coverage")
		}
	})
}

func TestAlarmSubscriptionGenerations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{cfg: Config{Enabled: true}, subscriptions: make(map[string]*gbSubscription)}
		arm := func() *gbSubscription {
			sub := &gbSubscription{subject: manscdp.CmdAlarm, deviceID: "local", expires: time.Hour, phase: "connecting", retired: make(chan struct{})}
			s.subscriptions["local|Alarm"] = sub
			return sub
		}
		check := func(want, match string) {
			t.Helper()
			phase, detail := s.AlarmSubscription("local")
			if phase != want || !strings.Contains(detail, match) || strings.Contains(detail, "private") {
				t.Fatalf("expected %s containing %q, got phase %s", want, match, phase)
			}
		}
		resp := func(code sip.StatusCode) sip.Response {
			return sip.NewResponse("", "SIP/2.0", code, "private", nil, "", nil)
		}
		sub := arm()
		responses := make(chan sip.Response, 1)
		responses <- resp(100)
		go s.awaitAlarmAnswer(sub, responses)
		synctest.Wait()
		check("connecting", "")
		time.Sleep(alarmAnswerTimeout)
		synctest.Wait()
		check("retrying", "超时")
		if sub.refreshAt != time.Now().Add(subRetryDelay) {
			t.Fatal("missing retry deadline")
		}
		replacement := arm()
		s.finishSubscription(sub, resp(200), "")
		check("connecting", "")
		accepted := resp(200)
		expires := sip.Expires(10)
		accepted.AppendHeader(&expires)
		s.finishSubscription(replacement, accepted, "")
		check("subscribed", "200")
		if replacement.refreshAt != time.Now().Add(8*time.Second) {
			t.Fatal("device lease ignored")
		}
		time.Sleep(10 * time.Second)
		check("retrying", "到期")
		// If a new transaction is still pending, expiry must remain visible
		// without discarding the response that can restore the lease.
		renew := arm()
		renew.validUntil = replacement.validUntil
		check("connecting", "到期")
		s.finishSubscription(renew, accepted, "")
		check("subscribed", "200")
		s.unsubscribeDevice("local")
		s.finishSubscription(replacement, resp(403), "")
		check("idle", "")
		sub = arm()
		expires = 0
		s.finishSubscription(sub, accepted, "")
		check("retrying", "有效期")
		sub = arm()
		close(responses)
		s.awaitAlarmAnswer(sub, responses)
		check("retrying", "最终应答")
	})
}

func TestAlarmLeasePeerAndTermination(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		devices := platform.NewDeviceManager(time.Hour)
		const peer = "127.0.0.1:5060"
		devices.Register(&platform.Device{ID: "local", NetAddr: peer, Transport: "tcp"})
		s := &Server{cfg: Config{Enabled: true}, deviceMgr: devices, subscriptions: make(map[string]*gbSubscription)}
		id := sip.CallID("dialog")
		from := &sip.FromHeader{Address: &sip.SipUri{FUser: sip.String{Str: "local"}, FHost: "localhost"}}
		sub := &gbSubscription{subject: manscdp.CmdAlarm, deviceID: "local", callID: id.String(), phase: "connecting", expires: time.Hour}
		s.subscriptions["local|Alarm"] = sub
		term := &sip.GenericHeader{HeaderName: "Subscription-State", Contents: "Terminated;reason=probation;retry-after=120"}
		notice := sip.NewRequest("", sip.NOTIFY, &sip.SipUri{FHost: "localhost"}, "SIP/2.0", []sip.Header{from, &id, term}, "", nil)
		notice.SetSource("127.0.0.1:5099")
		if s.endAlarmSubscription(notice) {
			t.Fatal("old connection revoked the current subscription")
		}
		notice.SetSource(peer)
		if !s.endAlarmSubscription(notice) || !sub.refreshAt.Equal(time.Now().Add(120*time.Second)) {
			t.Fatal("early termination lost its retry delay")
		}
		accepted := sip.NewResponse("", "SIP/2.0", 200, "", nil, "", nil)
		s.finishSubscription(sub, accepted, "")
		if !s.AlarmAcceptedAt("local").IsZero() {
			t.Fatal("late acceptance revived a terminated subscription")
		}
		next := &gbSubscription{subject: manscdp.CmdAlarm, deviceID: "local", phase: "connecting", expires: time.Hour}
		s.subscriptions["local|Alarm"] = next
		s.finishSubscription(next, accepted, "")
		for _, method := range []sip.RequestMethod{sip.MESSAGE, sip.NOTIFY} {
			legacy := sip.NewRequest("", method, &sip.SipUri{FHost: "localhost"}, "SIP/2.0", []sip.Header{from, &id}, "", nil)
			legacy.SetSource(peer)
			old := time.Now().Add(-time.Hour).Local().Format("2006-01-02T15:04:05")
			if !s.staleAlarm(legacy, "local", old, time.Now()) || s.staleAlarm(legacy, "local", "", time.Now()) {
				t.Fatal("legacy event time classification failed")
			}
			legacy.SetSource("127.0.0.1:5099")
			if !s.staleAlarm(legacy, "local", "", time.Now()) {
				t.Fatal("old TCP session granted native coverage")
			}
			devices.Register(&platform.Device{ID: "local", NetAddr: peer, Transport: "udp"})
			if s.staleAlarm(legacy, "local", "", time.Now()) {
				t.Fatal("valid UDP port change prevented coverage")
			}
			legacy.SetSource("127.0.0.2:5060")
			if !s.staleAlarm(legacy, "local", "", time.Now()) {
				t.Fatal("previous device address granted native coverage")
			}
			devices.Register(&platform.Device{ID: "local", NetAddr: peer, Transport: "tcp"})
		}
	})
}
