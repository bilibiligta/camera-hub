package api

import (
	"camera-hub/internal/model"
	"encoding/json"
	"testing"
	"time"
)

func TestReminderRecordingIsPerDeviceAndOptIn(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	r := s.hub.Recorder()
	for _, id := range []string{"nursery", "door"} {
		r.SetPlan(model.RecordingPlan{DeviceID: id, Enabled: true, EventWindowEnabled: true, EventPostSeconds: 30})
	}
	rule := s.hub.recordEvents(t.Context())
	gbMotion := model.Event{DeviceID: "door", Type: model.EventMotion, Data: map[string]any{"source": "gb28181"}}
	s.hub.emit(gbMotion)
	s.hub.emit(model.Event{DeviceID: "door", Type: model.EventBabyCry})
	const route = "/api/v1/record/policies/nursery"
	res := doRequest(t, s, "PUT", route, header, `{"record_reminders":true}`)
	var p struct {
		Allow bool `json:"record_reminders"`
	}
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &p) != nil || !p.Allow {
		t.Fatal("explicit recording opt-in lost")
	}
	gbMotion.DeviceID = "nursery"
	s.hub.emit(gbMotion)
	select {
	case got := <-rule:
		if got.Type != model.EventMotion || got.DeviceID != "nursery" {
			t.Fatal("classified alarm bypassed per-device recording permission")
		}
	case <-time.After(time.Second):
		t.Fatal("classified video alarm did not reach opted-in recorder")
	}
	for _, kind := range []model.EventType{model.EventBabyCry, model.EventBabyFaceCovered, model.EventGB28181Alarm} {
		if !kind.IsReminderOnly() {
			t.Fatal("reminder may not be treated as an actuator command")
		}
		s.hub.emit(model.Event{DeviceID: "nursery", Type: kind})
		select {
		case event := <-rule:
			if event.DeviceID != "nursery" || event.Type != kind {
				t.Fatal("incorrect recording event or default opt in")
			}
		case <-time.After(time.Second):
			t.Fatal("explicitly selected event failed to reach record supervisor")
		}
	}
	s.hub.rulesMu.Lock()
	s.hub.rules = map[string]bool{string(model.EventBabyCry): false, string(model.EventGB28181Alarm): false}
	s.hub.rulesMu.Unlock()
	s.hub.emit(gbMotion)
	s.hub.emit(model.Event{DeviceID: "nursery", Type: model.EventBabyCry})
	s.hub.emit(model.Event{DeviceID: "door", Type: model.EventHuman})
	select {
	case e := <-rule:
		if e.Type != model.EventHuman {
			t.Fatal("disabled reminder rule reached recorder")
		}
	case <-time.After(time.Second):
		t.Fatal("human event missing")
	}
}
