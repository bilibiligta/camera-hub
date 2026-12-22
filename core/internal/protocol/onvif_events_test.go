package protocol

import (
	"encoding/xml"
	"fmt"
	"testing"

	"camera-hub/internal/model"
)

func TestONVIFNotificationDataRefinesGenericTopic(t *testing.T) {
	tests := []struct {
		name      string
		topic     string
		item      string
		value     string
		operation string
		want      model.EventType
		ok        bool
	}{
		{name: "human", topic: "VideoSource/MotionAlarm", item: "IsHuman", value: "true", want: model.EventHuman, ok: true},
		{name: "loitering", topic: "VideoSource/MotionAlarm", item: "IsLoitering", value: "1", want: model.EventLoiter, ok: true},
		{name: "sound", topic: "RuleEngine/CellMotionDetector/Motion", item: "IsSoundDetected", value: "active", want: model.EventSound, ok: true},
		{name: "line crossing", topic: "VideoSource/MotionAlarm", item: "IsLineCrossed", value: "on", want: model.EventLineCross, ok: true},
		{name: "inactive", topic: "VideoSource/MotionAlarm", item: "IsHuman", value: "false"},
		{name: "unknown topic", topic: "Vendor/UnmappedAlarm", item: "IsHuman", value: "true"},
		{name: "initial state", topic: "VideoSource/MotionAlarm", item: "IsHuman", value: "true", operation: "Initialized"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := fmt.Sprintf(`<NotificationMessage><Topic>%s</Topic><Message><Message PropertyOperation="%s" UtcTime="2025-11-20T09:00:00Z"><Data><SimpleItem Name="%s" Value="%s"/></Data></Message></Message></NotificationMessage>`,
				tt.topic, tt.operation, tt.item, tt.value)
			var notification onvifNotification
			if err := xml.Unmarshal([]byte(payload), &notification); err != nil {
				t.Fatal(err)
			}
			event, ok := notification.event("camera")
			if ok != tt.ok {
				t.Fatalf("event() ok = %t, want %t", ok, tt.ok)
			}
			if tt.ok && (event.DeviceID != "camera" || event.Type != tt.want) {
				t.Fatalf("event() = %+v, want type %q", event, tt.want)
			}
		})
	}
}
