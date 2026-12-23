package protocol

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func TestONVIFEventTopicsRetryAfterTemporaryFailure(t *testing.T) {
	var probes, subscriptions, pulls, releases atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		switch {
		case r.URL.Path == "/device":
			respondONVIF(w, `<GetCapabilitiesResponse><Capabilities><Events><XAddr>/event</XAddr></Events></Capabilities></GetCapabilitiesResponse>`)
		case r.URL.Path == "/event" && strings.Contains(text, getEventProperties):
			if probes.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			respondONVIF(w, `<GetEventPropertiesResponse><TopicSet><RuleEngine><CellMotionDetector><Motion/></CellMotionDetector></RuleEngine></TopicSet></GetEventPropertiesResponse>`)
		case r.URL.Path == "/event" && strings.Contains(text, createPullPoint):
			subscriptions.Add(1)
			respondONVIF(w, `<CreatePullPointSubscriptionResponse><SubscriptionReference><Address>/pull</Address></SubscriptionReference></CreatePullPointSubscriptionResponse>`)
		case r.URL.Path == "/pull" && strings.Contains(text, subscriptionManager+"UnsubscribeRequest"):
			releases.Add(1)
			respondONVIF(w, `<UnsubscribeResponse/>`)
		case r.URL.Path == "/pull" && strings.Contains(text, pullMessages):
			if pulls.Add(1) == 1 {
				respondONVIF(w, `<s:Fault><s:Code><s:Value>other:ResourceUnknown</s:Value></s:Code></s:Fault>`)
				return
			}
			respondONVIF(w, `<PullMessagesResponse><NotificationMessage><Topic>VideoSource/MotionAlarm</Topic><Message><Message><Data><SimpleItem Name="IsMotion" Value="true"/></Data></Message></Message></NotificationMessage></PullMessagesResponse>`)
		default:
			t.Errorf("unexpected ONVIF request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	a := NewONVIFAdapter(model.DeviceConfig{ID: "retry-camera", ONVIFEndpoint: server.URL + "/device"}, server.Client(), nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events, err := a.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case event, open := <-events:
		if !open || event.Type != model.EventMotion {
			t.Fatalf("unexpected event after retry: open=%t event=%+v", open, event)
		}
		topics := a.EventTopics()
		if len(topics) != 1 || topics[0] != model.EventMotion {
			t.Fatalf("event topics were not refreshed: %v", topics)
		}
	case <-ctx.Done():
		t.Fatal("event subscription did not reconnect after temporary failure")
	}
	cancel()
	for range events {
	}
	if probes.Load() != 2 || subscriptions.Load() != 2 || pulls.Load() != 2 || releases.Load() != 2 {
		t.Fatalf("unexpected retry lifecycle probes=%d subscriptions=%d pulls=%d releases=%d", probes.Load(), subscriptions.Load(), pulls.Load(), releases.Load())
	}
}
