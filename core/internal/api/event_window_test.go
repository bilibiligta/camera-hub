package api

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/record"
)

func TestEventWindowPolicy(t *testing.T) {
	s, auth, dir := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	const route = "/api/v1/record/policies/cam"
	r := s.hub.Recorder()
	r.SetPlan(model.RecordingPlan{DeviceID: "cam", Enabled: true})
	assertView := func(body string, pre, post int, enabled bool) {
		t.Helper()
		var view struct {
			Pre    int  `json:"event_pre_seconds"`
			Post   int  `json:"event_post_seconds"`
			Window bool `json:"event_window_enabled"`
		}
		if err := json.Unmarshal([]byte(body), &view); err != nil || view.Pre != pre || view.Post != post || view.Window != enabled {
			t.Fatalf("unexpected pre/post window: %+v %v", view, err)
		}
	}
	assertView(doRequest(t, s, "GET", route, header, "").Body.String(), 150, 150, false)
	res := doRequest(t, s, "PUT", route, header, `{"event_recording":true,"event_window_enabled":true}`)
	if res.Code != 200 {
		t.Fatal(res.Code)
	}
	assertView(res.Body.String(), 150, 150, true)
	res = doRequest(t, s, "PUT", route, header, `{"event_pre_seconds":60,"event_post_seconds":240,"segment_minutes":3}`)
	assertView(res.Body.String(), 60, 240, true)
	for _, bad := range []string{`{"event_pre_seconds":-1}`, `{"event_post_seconds":0}`, `{"event_pre_seconds":3601}`,
		`{"event_post_seconds":999999999}`, `{"segment_minutes":0}`, `{"segment_minutes":61}`} {
		if w := doRequest(t, s, "PUT", route, header, bad); w.Code != 400 {
			t.Errorf("invalid policy returned %d", w.Code)
		}
	}
	assertView(doRequest(t, s, "GET", route, header, "").Body.String(), 60, 240, true)
	restarted := record.NewRecorder(nil, control.NewSafetyState(), model.RecordConfig{})
	restarted.SetPlan(model.RecordingPlan{DeviceID: "cam", Enabled: true})
	if err := restarted.LoadPlans(filepath.Join(dir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	plan, ok := restarted.Plan("cam")
	if !ok {
		t.Fatal("missing policy")
	}
	data, _ := json.Marshal(plan)
	assertView(string(data), 60, 240, true)
	var persisted struct {
		Minutes int `json:"segment_minutes"`
	}
	if json.Unmarshal(data, &persisted) != nil || persisted.Minutes != 3 {
		t.Fatal("lost segment length")
	}
	res = doRequest(t, s, "PUT", route, header, `{"event_pre_seconds":0,"event_post_seconds":300}`)
	assertView(res.Body.String(), 0, 300, true)
}
