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
	"testing/synctest"
	"time"

	"camera-hub/internal/model"
)

func TestONVIFUnquotedTopicAttribute(t *testing.T) {
	transport := onvifMemoryTransport(func(w http.ResponseWriter, r *http.Request, body string) {
		if strings.Contains(body, getEventProperties) {
			respondONVIF(w, `<GetEventPropertiesResponse><TopicSet><CellMotionDetector><People Topic=true/><Motion Topic=true/></CellMotionDetector></TopicSet></GetEventPropertiesResponse>`)
		} else {
			respondONVIF(w, `<PullMessagesResponse test=true/>`)
		}
	})
	a := NewONVIFAdapter(model.DeviceConfig{ID: "unit", ONVIFEndpoint: "camera.invalid"}, &http.Client{Transport: transport}, nil)
	defer a.Close()
	attempt := a.begin()
	if !a.discoverEventTopics(t.Context(), a.endpoint.String(), attempt) ||
		!slices.Equal(a.EventTopics(), []model.EventType{model.EventHuman, model.EventMotion}) {
		t.Fatal("missing declared topics")
	}
	if _, err := a.soap(t.Context(), a.endpoint.String(), pullMessages, pullBody); err == nil {
		t.Fatal("relaxed parser leaked into actual notifications")
	}
}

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
			events := notification.events("camera")
			if !tt.ok {
				if len(events) != 0 {
					t.Fatalf("unexpected %d events", len(events))
				}
				return
			}
			if len(events) != 1 || events[0].DeviceID != "camera" || events[0].Type != tt.want {
				t.Fatalf("events() = %+v, want type %q", events, tt.want)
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
			events := n.events("camera")
			if tc.want == "" && len(events) == 0 {
				return
			}
			if len(events) != 1 || events[0].Type != tc.want {
				t.Fatalf("mixed notification gave %+v, want %q", events, tc.want)
			}
		})
	}
}

func TestONVIFPullMultipleClassifications(t *testing.T) {
	for _, tc := range []struct {
		name, topic, fields string
		count               int
		want                []model.EventType
	}{
		{"smart", "RuleEngine/CellMotionDetector/TpSmartEvent", "IsHuman=true IsPeople=1 IsIntrusion=1 IsLineCross=1", 1, []model.EventType{model.EventHuman, model.EventAreaIntrusion, model.EventLineCross}},
		{"mixed", "VideoSource/MotionAlarm", "IsHuman=1 IsMotion=1 IsLoitering=1 IsSoundDetected=1 IsIntrusion=1 IsLineCross=1", 50, []model.EventType{model.EventHuman, model.EventMotion, model.EventLoiter, model.EventSound, model.EventAreaIntrusion, model.EventLineCross}},
		{"cleared", "VideoSource/MotionAlarm", "IsHuman=1 IsLineCross=1 IsPeople=0", 1, []model.EventType{model.EventLineCross}},
		{"specific", "RuleEngine/PeopleDetector/People", "IsIntrusion=0 IsPeople=1", 1, []model.EventType{model.EventHuman}},
		{"inactive", "VideoSource/MotionAlarm", "IsHuman=1 IsLineCross=1 State=0", 1, nil},
		{"burst", "VideoSource/MotionAlarm", "State=1", 50, []model.EventType{model.EventMotion}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				msg := "<NotificationMessage><Topic>" + tc.topic + `</Topic><Message><Message UtcTime="2026-12-25T12:00:00Z"><Source><SimpleItem Name="ChannelID" Value="7"/></Source><Data>`
				for _, field := range strings.Fields(tc.fields) {
					name, value, _ := strings.Cut(field, "=")
					msg += fmt.Sprintf(`<SimpleItem Name="%s" Value="%s"/>`, name, value)
				}
				msg += "</Data></Message></Message></NotificationMessage>"
				transport := onvifMemoryTransport(func(w http.ResponseWriter, r *http.Request, body string) {
					switch {
					case strings.Contains(body, "GetCapabilities"):
						respondONVIF(w, "<GetCapabilitiesResponse/>")
					case strings.Contains(body, getEventProperties):
						respondONVIF(w, "<GetEventPropertiesResponse/>")
					case strings.Contains(body, createPullPoint):
						respondONVIF(w, "<CreatePullPointSubscriptionResponse><SubscriptionReference><Address>/pull</Address></SubscriptionReference></CreatePullPointSubscriptionResponse>")
					case strings.Contains(body, pullMessages):
						respondONVIF(w, "<PullMessagesResponse>"+strings.Repeat(msg, tc.count)+"</PullMessagesResponse>")
					case strings.Contains(body, subscriptionManager+"UnsubscribeRequest"):
						respondONVIF(w, "<UnsubscribeResponse/>")
					default:
						t.Error("unexpected SOAP operation")
						http.NotFound(w, r)
					}
				})
				a := NewONVIFAdapter(model.DeviceConfig{ID: "cam", ONVIFEndpoint: "camera.invalid"}, &http.Client{Transport: transport}, nil)
				defer a.Close()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				events, err := a.Events(ctx)
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if a.EventStatus() != "subscribed" {
					t.Fatal("pull failed")
				}
				cancel()
				var got []model.EventType
				for e := range events {
					if e.DeviceID != "cam" || e.Data["channel"] != 7 || e.Timestamp.Format(time.RFC3339) != "2026-12-25T12:00:00Z" {
						t.Fatal("lost event metadata")
					}
					e.Data["channel"] = 0
					got = append(got, e.Type)
				}
				if !slices.Equal(got, slices.Repeat(tc.want, tc.count)) {
					t.Fatalf("received %d events, expected %d", len(got), tc.count*len(tc.want))
				}
			})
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
