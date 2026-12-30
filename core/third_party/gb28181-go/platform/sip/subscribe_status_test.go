package sip

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ghettovoice/gosip/sip"
	"github.com/mickeyzzc/gb28181-go/manscdp"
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
