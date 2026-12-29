package sip

import (
	"fmt"
	"testing"
	"time"

	"github.com/ghettovoice/gosip"
	"github.com/ghettovoice/gosip/sip"
	"github.com/mickeyzzc/gb28181-go/platform"
)

type dispatchResponder struct {
	gosip.Server
	status sip.StatusCode
	count  int
}

func (r *dispatchResponder) RespondOnRequest(_ sip.Request, code sip.StatusCode, _, _ string, _ []sip.Header) (sip.ServerTransaction, error) {
	r.status = code
	r.count++
	return nil, nil
}

func TestRejectQueryAsDeviceNotification(t *testing.T) {
	for _, method := range []sip.RequestMethod{sip.MESSAGE, sip.NOTIFY} {
		for _, kind := range []string{"Alarm", "MobilePosition", "Catalog", "RecordInfo"} {
			t.Run(string(method)+"/"+kind, func(t *testing.T) {
				sm := platform.NewSessionManager(platform.NewPortManager(1, 1), "hub")
				defer sm.StopAll()
				s := NewServer(Config{}, platform.NewDeviceManager(time.Minute), sm, nil)
				responder := &dispatchResponder{}
				s.gosipSrv = responder
				bus := NewEventBus(4)
				s.SetEventBus(bus)
				events := make(chan Event, 2)
				if err := bus.Subscribe(TopicGB28181Alarm, events, 0); err != nil {
					t.Fatal(err)
				}
				defer bus.Unsubscribe(TopicGB28181Alarm, events)
				body := fmt.Sprintf("<Query><CmdType>%s</CmdType><SN>1</SN><DeviceID>fixture</DeviceID></Query>", kind)
				req := sip.NewRequest("", method, &sip.SipUri{FHost: "localhost"}, "SIP/2.0", nil, body, nil)
				if method == sip.MESSAGE {
					s.handleMessage(req, nil)
				} else {
					s.handleNotify(req, nil)
				}
				if responder.count != 1 || responder.status != 400 || len(events) != 0 || len(s.alarmRing) != 0 || len(s.posRing) != 0 {
					t.Fatal("unexpected body accepted or notification emitted")
				}
			})
		}
	}
}
