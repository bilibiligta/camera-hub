package gb28181

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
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
				event, id, found := strings.Cut(m.Headers["Event"], ";id=")
				if _, err := strconv.ParseUint(id, 10, 16); !found || err != nil || !strings.EqualFold(event, "presence") {
					t.Error("alarm Event lacks a numeric presence id")
				}
				if !strings.Contains(m.From, "sip:"+cam.svc.cfg.ServerID+"@"+cam.svc.cfg.Realm+">") {
					t.Error("alarm From does not identify the configured GB domain")
				}
				if !strings.Contains(m.Contact, "@"+cam.conn.RemoteAddr().String()) ||
					!strings.Contains(m.To, testDevice+"@"+cam.conn.LocalAddr().String()) ||
					!strings.Contains(m.RequestURI, testDevice+"@"+cam.conn.LocalAddr().String()) {
					t.Error("alarm subscription changed signaling routes")
				}
				if !strings.Contains(m.Body, "<Query>") || strings.Contains(m.Body, "<Interval>") ||
					!strings.Contains(m.Body, "<DeviceID>"+testDevice+"</DeviceID>") || m.Expires == "" ||
					!strings.EqualFold(m.ContentType, "Application/MANSCDP+xml") || m.ContentLength != len(m.Body) {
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
				if got := cam.svc.AlarmAcceptedAt(testChannel); got.IsZero() == (want == "subscribed") {
					t.Fatal("coverage lease did not follow alarm response")
				}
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
	check("retrying", "重新注册或离线恢复")
	// A rejected subscription must not discard spontaneous native alarms.
	// Receiving one event must not grant a lease for future events either.
	for i, method := range []string{"MESSAGE", "NOTIFY"} {
		msg := cam.request(method)
		msg.ContentType = "Application/MANSCDP+xml"
		desc := []string{"Office motion", "Entrance motion detected near vendor"}[i]
		msg.Body = fmt.Sprintf(`<Notify><CmdType>Alarm</CmdType><SN>%d</SN><DeviceID>%s</DeviceID><AlarmMethod>5</AlarmMethod><AlarmDescription>%s</AlarmDescription><Info><AlarmType>2</AlarmType></Info></Notify>`, i+10, testChannel, desc)
		cam.send(msg)
		if res := cam.wait("", ""); res.StatusCode != 200 || res.CallID != msg.CallID {
			t.Fatalf("%s alarm not acknowledged after subscription rejection", method)
		}
		select {
		case evt := <-cam.sink.events:
			if evt.Data["native_type"] != string(model.EventMotion) || evt.Data["source"] != "gb28181" || evt.Data["channel_id"] != testChannel {
				t.Errorf("%s lost native motion category after subscription rejection", method)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s alarm not delivered", method)
		}
		check("retrying", "403")
	}
	// An authenticated REGISTER should start a fresh transaction even
	// though the plain 403 stopped periodic retries.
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
