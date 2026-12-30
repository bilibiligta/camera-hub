package device

import (
	"net"
	"testing"
	"time"
)

func TestAlarmPresenceEventUDP(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("cannot open loopback")
	}
	defer conn.Close()
	addr := conn.LocalAddr().(*net.UDPAddr)
	s := &Server{sipConn: conn, notifier: newDeviceNotifier()}
	s.notifier.bind(conn, "fixture", "localhost", addr.IP.String(), uint16(addr.Port))
	read := func() SipMessage {
		t.Helper()
		conn.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 4096)
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatal("missing loopback packet")
		}
		msg, err := Parse(buf[:n])
		if err != nil {
			t.Fatal("malformed loopback packet")
		}
		return msg
	}
	for _, event := range []string{"presence;id=4321", "presence", "Alarm"} {
		req := SipMessage{
			Method: "SUBSCRIBE", CallID: "test", CSeq: "1 SUBSCRIBE",
			From: "<sip:hub@localhost>", To: "<sip:fixture@localhost>",
			Headers: map[string]string{"Event": event},
			Body:    "<Query><CmdType>Alarm</CmdType><SN>1</SN><DeviceID>fixture</DeviceID></Query>",
		}
		s.handleSubscribe(req, addr)
		if read().StatusCode != 200 || !s.notifier.Subscribed(EventAlarm) ||
			!s.notifier.SendAlarm("1", "5", "2026-01-01T00:00:00", "1", "") {
			t.Fatal("alarm was not booked")
		}
		if notify := read(); notify.Method != "NOTIFY" || notify.Headers["Event"] != event {
			t.Fatal("NOTIFY lost subscription Event")
		}
	}
}
