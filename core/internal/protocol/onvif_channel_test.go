package protocol

import (
	"camera-hub/internal/model"
	"encoding/xml"
	"testing"
)

func TestONVIFChannelWhitelist(t *testing.T) {
	for _, v := range []string{"2", "0", "-1", "65536", "serial", "rtsp://invalid"} {
		var n onvifNotification
		if err := xml.Unmarshal([]byte(`<NotificationMessage><Topic>RuleEngine/IntrusionDetector/Alarm</Topic><Message><Message><Source><SimpleItem Name="SerialNumber" Value="123"/><SimpleItem Name="ChannelID" Value="`+v+`"/></Source></Message></Message></NotificationMessage>`), &n); err != nil {
			t.Fatal(err)
		}
		e, ok := n.event("cam")
		if !ok || e.Type != model.EventAreaIntrusion {
			t.Fatal("intrusion missing")
		}
		if v == "2" || v == "0" {
			if len(e.Data) != 1 || e.Data["channel"] != int(v[0]-'0') {
				t.Fatal("lost channel")
			}
		} else if len(e.Data) != 0 {
			t.Fatal("unexpected metadata")
		}
	}
}
