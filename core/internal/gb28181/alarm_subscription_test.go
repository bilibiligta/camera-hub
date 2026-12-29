package gb28181

import (
	"strings"
	"testing"
	"time"

	"github.com/mickeyzzc/gb28181-go/device"
	"github.com/mickeyzzc/gb28181-go/manscdp"
)

func TestAlarmSubscriptionLoopback(t *testing.T) {
	cam := loopback(t, "tcp4")
	cam.register()
	tags := make(map[string]bool)
	next := func() device.SipMessage {
		t.Helper()
		cam.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			m := cam.next()
			if m.Method == "SUBSCRIBE" && strings.Contains(m.Body, "<CmdType>Alarm</CmdType>") {
				_, tag, ok := strings.Cut(m.From, ";tag=")
				if !ok || tag == "" || tags[tag] {
					t.Fatal("new Alarm subscription requires a distinct From tag")
				}
				tags[tag] = true
				if !strings.Contains(m.Body, "<Query>") || strings.Contains(m.Body, "<Interval>") || !strings.EqualFold(m.Headers["Event"], "presence") {
					t.Fatal("invalid Alarm subscription request")
				}
				return m
			}
			if m.Method != "" {
				cam.send(device.Build200OK(m, "", ""))
			}
		}
	}
	check := func(want, match string) {
		t.Helper()
		until := time.Now().Add(time.Second)
		for {
			phase, detail := cam.svc.AlarmSubscription(testChannel)
			if strings.Contains(detail, testDevice) || strings.Contains(detail, testChannel) || strings.Contains(detail, "private") {
				t.Fatal("subscription detail exposed device data")
			}
			if phase == want && strings.Contains(detail, match) {
				return
			}
			if time.Now().After(until) {
				t.Fatalf("expected %s containing %q, got phase %s", want, match, phase)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	first := next()
	cam.catalog()
	check("connecting", "等待")
	resp := device.Build200OK(first, "", "")
	resp.StatusCode = 100
	cam.send(resp)
	check("connecting", "等待")
	resp.StatusCode = 200
	resp.Expires = "2"
	cam.send(resp)
	check("subscribed", "200")
	renew := next()
	check("connecting", "续订")
	resp = device.Build200OK(renew, "", "")
	resp.StatusCode = 403
	cam.send(resp)
	check("retrying", "403")
	// An authenticated REGISTER should retry immediately, without waiting
	// for the rejected transaction's backoff or losing the catalog.
	cam.registerWithOnlineCount(1)
	resub := next()
	check("connecting", "等待")
	check("connecting", "上次被拒绝（SIP 403）")
	cam.send(device.Build200OK(resub, "", ""))
	check("subscribed", "200")
	if _, detail := cam.svc.AlarmSubscription(testChannel); strings.Contains(detail, "403") {
		t.Fatal("rejection outlived a successful resubscription")
	}

	// A device may report OFF and then OK without a new REGISTER.
	cam.registerWithOnlineCount(1)
	refused := device.Build200OK(next(), "", "")
	refused.StatusCode = 403
	cam.send(refused)
	check("retrying", "403")
	cam.message(manscdp.Keepalive{CmdType: manscdp.CmdKeepalive, SN: 5, DeviceID: testDevice, Status: "OFF"})
	check("idle", "离线")
	cam.message(manscdp.Keepalive{CmdType: manscdp.CmdKeepalive, SN: 6, DeviceID: testDevice, Status: "OK"})
	resumed := next()
	check("connecting", "等待")
	if _, detail := cam.svc.AlarmSubscription(testChannel); strings.Contains(detail, "403") {
		t.Fatal("rejection outlived the offline period")
	}
	cam.send(device.Build200OK(resumed, "", ""))
	check("subscribed", "200")

	cam.svc.devices.MarkOffline(testDevice)
	cam.svc.server.SuspendSubscriptions(testDevice)
	check("idle", "离线")
	cam.svc.devices.Touch(testDevice)
	retry := next()
	check("connecting", "等待")
	cam.send(device.Build200OK(retry, "", ""))
	check("subscribed", "200")
	if cam.svc.sessions.SessionCount() != 0 {
		t.Fatal("subscription opened media")
	}
	if err := cam.svc.Stop(); err != nil {
		t.Fatal(err)
	}
	check("idle", "未运行")
}
