package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"camera-hub/internal/model"
)

func TestRecordWeeklyPolicy(t *testing.T) {
	server, auth, _ := newTestServer(t)
	defer server.hub.Close()
	header := adminHeader(t, auth)
	recorder := server.hub.Recorder()
	recorder.SetPlan(model.RecordingPlan{DeviceID: "a", Enabled: true})
	recorder.SetPlan(model.RecordingPlan{DeviceID: "b", Enabled: true})

	const policy = "/api/v1/record/policies/a"
	const legacy = "/api/v1/record/plans/a"
	const periods = `[{"days":[1,3],"start":"09:00","end":"12:00"},{"days":[1,6],"start":"20:00","end":"03:30"}]`
	const schedule = `{"enabled":true,"periods":` + periods + `}`
	check := func(method, path, body string, minutes int) {
		t.Helper()
		res := doRequest(t, server, method, path, header, body)
		var view recordPolicyView
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &view) != nil {
			t.Fatalf("policy request failed (%d)", res.Code)
		}
		data, err := json.Marshal(view.Schedule)
		if err != nil || string(data) != schedule || view.SegmentMinutes != minutes || !view.Enabled ||
			view.EventRecording || view.EventPreSeconds != 150 || view.EventPostSeconds != 150 {
			t.Fatalf("invalid schedule or other policy fields changed, segment=%d", view.SegmentMinutes)
		}
	}
	check("PUT", policy, `{"segment_minutes":1,"event_recording":false,"schedule":`+schedule+`}`, 1)
	check("GET", legacy, "", 1)
	check("PUT", legacy, `{"segment_minutes":60}`, 60)
	check("PUT", policy, `{"schedule":`+schedule+`}`, 60)
	if p, _ := recorder.Plan("b"); p.SegmentMinutes != 0 || recorder.Schedule("b").Enabled {
		t.Fatal("another device was modified")
	}
	// An older client can keep sending a single period on another device.
	const single = `{"schedule":{"enabled":true,"days":[6],"start":"21:30","end":"02:00"}}`
	old := doRequest(t, server, "PUT", "/api/v1/record/plans/b", header, single)
	var oldView recordPolicyView
	if old.Code != http.StatusOK || json.Unmarshal(old.Body.Bytes(), &oldView) != nil ||
		oldView.Schedule.Start != "21:30" || len(oldView.Schedule.Days) != 1 || oldView.Schedule.Days[0] != 6 ||
		oldView.Schedule.End != "02:00" || len(oldView.Schedule.Periods) != 0 {
		t.Fatal("legacy single period was not preserved")
	}
	before, _ := recorder.Plan("a")
	for _, bad := range []string{
		`{"segment_minutes":0}`, `{"segment_minutes":61}`, `{"segment_minutes":1.5}`, `{"segment_minutes":-1}`, `{"segment_minutes":null}`,
		`{"schedule":{"enabled":true,"periods":[]}}`,
		`{"schedule":{"enabled":true,"days":[2],"start":"12:00","end":"14:00","periods":` + periods + `}}`,
		`{"schedule":{"enabled":true,"periods":[{"days":[null],"start":"01:00","end":"02:00"}]}}`,
		`{"schedule":{"enabled":true,"periods":[{}]}}`,
		`{"schedule":{"enabled":true,"periods":"wrong"}}`,
	} {
		res := doRequest(t, server, "PUT", policy, header, bad)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"error"`) {
			t.Errorf("invalid policy %s returned %d", bad, res.Code)
		}
	}
	broken := strings.Replace(schedule, "03:30", "24:30", 1)
	res := doRequest(t, server, "PUT", policy, header, `{"enabled":false,"segment_minutes":5,"schedule":`+broken+`}`)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "第 2 个时段") {
		t.Fatal("missing field-specific error")
	}
	if after, _ := recorder.Plan("a"); before != after {
		t.Fatal("failed policy update changed plan")
	}
	check("GET", policy, "", 60)
}

func TestRecordPolicySaveError(t *testing.T) {
	server, auth, dir := newTestServer(t)
	defer server.hub.Close()
	header := adminHeader(t, auth)
	recorder := server.hub.Recorder()
	recorder.SetPlan(model.RecordingPlan{DeviceID: "a", Enabled: true, SegmentMinutes: 15})
	if err := os.Mkdir(filepath.Join(dir, "settings.json.recording.json"), 0700); err != nil {
		t.Fatal(err)
	}
	const route = "/api/v1/record/policies/a"
	const body = `{"segment_minutes":3,"schedule":{"enabled":true,"periods":[{"days":[0],"start":"08:00","end":"10:00"}]}}`
	if res := doRequest(t, server, "PUT", route, "", body); res.Code != http.StatusUnauthorized {
		t.Fatal("unauthenticated request accepted")
	}
	res := doRequest(t, server, "PUT", route, header, body)
	var detail struct {
		Error string `json:"error"`
	}
	if res.Code != http.StatusInternalServerError || json.Unmarshal(res.Body.Bytes(), &detail) != nil ||
		!strings.Contains(detail.Error, "保存失败") || strings.Contains(detail.Error, dir) {
		t.Fatal("missing or unsafe save error")
	}
	if p, _ := recorder.Plan("a"); p.SegmentMinutes != 15 || recorder.Schedule("a").Enabled {
		t.Fatal("failed HTTP save mutated the plan")
	}
}
