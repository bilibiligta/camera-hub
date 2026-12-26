package protocol

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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
		{name: "people", topic: "tns1:RuleEngine/CellMotionDetector/People", item: "IsPeople", value: "true", want: model.EventHuman, ok: true},
		{name: "people clear", topic: "RuleEngine/CellMotionDetector/People", item: "IsPeople", value: "false"},
		{name: "people detector", topic: "RuleEngine/PeopleDetector/People", item: "IsPeople", value: "1", want: model.EventHuman, ok: true},
		{name: "line", topic: "RuleEngine/CellMotionDetector/LineCross", item: "IsLineCross", value: "true", want: model.EventLineCross, ok: true},
		{name: "line clear", topic: "RuleEngine/CellMotionDetector/LineCross", item: "IsLineCross", value: "0"},
		{name: "intrusion clear", topic: "RuleEngine/CellMotionDetector/Intrusion", item: "IsIntrusion", value: "false"},
		{name: "smart intrusion", topic: "tns1:RuleEngine/TPSmartEventDetector/TPSmartEvent", item: "IsIntrusion", value: "1", want: model.EventAreaIntrusion, ok: true},
		{name: "smart pet", topic: "RuleEngine/CellMotionDetector/TpSmartEvent", item: "IsPet", value: "true"},
		{name: "tamper is not motion", topic: "RuleEngine/CellMotionDetector/Tamper", item: "IsTamper", value: "true"},
		{name: "people counting", topic: "RuleEngine/PeopleCounting", item: "IsPeople", value: "true"},
		{name: "loitering", topic: "VideoSource/MotionAlarm", item: "IsLoitering", value: "1", want: model.EventLoiter, ok: true},
		{name: "sound", topic: "RuleEngine/CellMotionDetector/Motion", item: "IsSoundDetected", value: "active", want: model.EventSound, ok: true},
		{name: "line crossing", topic: "VideoSource/MotionAlarm", item: "IsLineCrossed", value: "on", want: model.EventLineCross, ok: true},
		{name: "lens covered", topic: "VideoSource/VideoBlind", item: "IsVideoBlind", value: "true", want: "video_tamper", ok: true},
		{name: "masked video", topic: "RuleEngine/TamperDetector/VideoMask", item: "State", value: "1", want: "video_tamper", ok: true},
		{name: "lens clear", topic: "VideoSource/VideoBlind", item: "IsVideoBlind", value: "false"},
		{name: "mask disabled", topic: "RuleEngine/TamperDetector/VideoMask", item: "IsMasked", value: "0"},
		{name: "not infant cover", topic: "RuleEngine/FaceCover", item: "IsMasked", value: "true"},
		{name: "not focus tamper", topic: "VideoSource/Tampering/Defocus", item: "State", value: "true"},
		{name: "not configured mask", topic: "VideoSource/PrivacyMask", item: "State", value: "true"},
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

func TestONVIFSpecificDetectorTopics(t *testing.T) {
	var topics eventTopics
	if err := xml.Unmarshal([]byte(`<TopicSet><RuleEngine><CellMotionDetector><People/><LineCross/><Intrusion/><TpSmartEvent/></CellMotionDetector></RuleEngine></TopicSet>`), &topics); err != nil {
		t.Fatal(err)
	}
	want := eventTopics{model.EventHuman, model.EventLineCross, model.EventAreaIntrusion}
	slices.Sort(want)
	if !slices.Equal(topics, want) {
		t.Fatalf("detector topics = %v, want %v", topics, want)
	}
	topics = nil
	if err := xml.Unmarshal([]byte(`<TopicSet><RuleEngine><CellMotionDetector><MessageDescription/></CellMotionDetector></RuleEngine></TopicSet>`), &topics); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(topics, eventTopics{model.EventMotion}) {
		t.Fatalf("standalone detector topics = %v", topics)
	}
}

func TestONVIFMixedMotionFields(t *testing.T) {
	for _, tc := range []struct {
		fields string
		want   model.EventType
	}{
		{"IsHuman=false IsMotion=true", model.EventMotion},
		{"IsMotionDetected=1 IsHuman=0", model.EventMotion},
		{"IsLineCrossed=no IsHuman=yes", model.EventHuman},
		{"IsHuman=1 IsSoundDetected=off", model.EventHuman},
		{"IsHuman=false IsSoundDetected=false", ""},
		{"IsMotion=true IsHuman=true State=false", ""},
		{"IsMotion=false IsHuman=true", ""},
		{"IsHuman=false IsHuman=true", ""},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			payload := "<NotificationMessage><Topic>VideoSource/MotionAlarm</Topic><Message><Message><Data>"
			for _, field := range strings.Fields(tc.fields) {
				name, value, _ := strings.Cut(field, "=")
				payload += fmt.Sprintf(`<SimpleItem Name="%s" Value="%s"/>`, name, value)
			}
			var n onvifNotification
			if err := xml.Unmarshal([]byte(payload+"</Data></Message></Message></NotificationMessage>"), &n); err != nil {
				t.Fatal(err)
			}
			if e, ok := n.event("camera"); ok != (tc.want != "") || e.Type != tc.want {
				t.Fatalf("mixed notification gave %q, want %q", e.Type, tc.want)
			}
		})
	}
}

func TestONVIFMixedNativeMediaAndEvents(t *testing.T) {
	feed := nativeTestCamera(t)
	var stops, releases atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		switch {
		case r.URL.Path == "/device" && strings.Contains(body, "GetCapabilities"):
			respondONVIF(w, `<GetCapabilitiesResponse><Capabilities><PTZ><XAddr>/ptz</XAddr></PTZ><Events><XAddr>/events</XAddr></Events></Capabilities></GetCapabilitiesResponse>`)
		case r.URL.Path == "/ptz" && strings.Contains(body, "<tptz:Stop>") && strings.Contains(body, ">control<"):
			stops.Add(1)
			respondONVIF(w, "<StopResponse/>")
		case r.URL.Path == "/events" && strings.Contains(body, getEventProperties):
			respondONVIF(w, "<GetEventPropertiesResponse/>")
		case r.URL.Path == "/events" && strings.Contains(body, createPullPoint):
			respondONVIF(w, `<CreatePullPointSubscriptionResponse><SubscriptionReference><Address>/pull</Address></SubscriptionReference></CreatePullPointSubscriptionResponse>`)
		case r.URL.Path == "/pull" && strings.Contains(body, pullMessages):
			respondONVIF(w, `<PullMessagesResponse><NotificationMessage><Topic>VideoSource/MotionAlarm</Topic><Message><Message><Data><SimpleItem Name="IsMotion" Value="true"/><SimpleItem Name="IsHuman" Value="false"/></Data></Message></Message></NotificationMessage></PullMessagesResponse>`)
		case r.URL.Path == "/pull" && strings.Contains(body, subscriptionManager+"UnsubscribeRequest"):
			releases.Add(1)
			respondONVIF(w, "<UnsubscribeResponse/>")
		default:
			t.Error("unexpected media or control request on SOAP service")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a := NewONVIFAdapter(model.DeviceConfig{
		ID: "mixed", Protocol: model.ProtocolONVIF, ONVIFVideo: "rtsp", RTSPURL: feed.LocalURL(),
		ONVIFEndpoint: server.URL + "/device", ONVIFProfile: "control",
	}, loopbackClient(t), nil)
	defer a.Close()
	input, err := a.MediaInput(t.Context(), "main")
	if err != nil {
		t.Fatal("independent RTSP input unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events, err := a.Events(ctx)
	if err != nil {
		t.Fatal("subscription failed")
	}
	defer func() {
		cancel()
		for range events {
		}
		if releases.Load() != 1 {
			t.Error("subscription was not released exactly once")
		}
	}()
	if err := a.PTZ(ctx, model.PTZCommand{Direction: model.PTZStop}); err != nil || stops.Load() != 1 {
		t.Fatal("PTZ did not reach the control profile")
	}
	if _, err := a.AnswerPreview(ctx, "main", nativeVideoOffer(t)); err != nil || feed.Readers() != 1 {
		t.Fatal("preview did not share the independent RTSP source")
	}
	assertNativePackets(t, input)
	if event, ok := <-events; !ok || event.DeviceID != "mixed" || event.Type != model.EventMotion {
		t.Fatal("native motion notification missing during preview")
	}
}

func TestXMVideoBlindDoesNotImplyInfantFaceCover(t *testing.T) {
	a := XMAdapter{RTSPAdapter: &RTSPAdapter{device: &model.Device{ID: "door"}}}
	for _, name := range []string{"VideoBlind", "VideoBlindDetect", "BlindDetect"} {
		var reply xmReply
		reply.AlarmInfo.Event, reply.AlarmInfo.Status = name, "Start"
		event, ok := a.alarmEvent(reply)
		if !ok || event.Type != "video_tamper" || event.Data["source"] != "xm" {
			t.Fatalf("lens obstruction lost for %s", name)
		}
		reply.AlarmInfo.Status = "Stop"
		if _, ok := a.alarmEvent(reply); ok {
			t.Fatal("alarm end must not produce another event")
		}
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

	a := NewONVIFAdapter(model.DeviceConfig{ID: "retry-camera", ONVIFEndpoint: server.URL + "/device"}, loopbackClient(t), nil)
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
