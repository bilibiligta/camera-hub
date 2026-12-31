package api

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/algorithm"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

func TestEventRoleReadsOnlyEvents(t *testing.T) {
	t.Setenv("CAMERA_HUB_EVENT_PASSWORD", testPassword)
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	_ = adminHeader(t, auth)
	token, _, _, err := auth.Login("event", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{"/events/list": 200, "/devices": 403, "/recordings": 403, "/settings": 403, "/gb28181/status": 403, "/devices/abc/webrtc": 403} {
		method := "GET"
		if strings.HasSuffix(path, "webrtc") {
			method = "POST"
		}
		if rec := doRequest(t, s, method, "/api/v1"+path, "Bearer "+token, ""); rec.Code != want {
			t.Errorf("event role %s: %d", path, rec.Code)
		}
	}
}

func TestGBAlarmDeviceAlias(t *testing.T) {
	h := &Hub{events: make(chan model.Event, 2), configs: map[string]model.DeviceConfig{}}
	h.configs["front"] = model.DeviceConfig{Protocol: model.ProtocolGB28181, GB28181DeviceID: "parent", GB28181Channel: "video-1", Enabled: true}
	h.configs["rear"] = model.DeviceConfig{Protocol: model.ProtocolGB28181, GB28181DeviceID: "parent", GB28181Channel: "video-2", Enabled: true}
	for _, tc := range []struct{ parent, channel, expected string }{{"parent", "video-1", "front"}, {"parent", "video-2", "rear"}, {"wrong", "video-1", "wrong"}, {"parent", "", "parent"}, {"video-1", "video-1", "front"}} {
		h.Emit(model.Event{Type: model.EventGB28181Alarm, DeviceID: tc.parent, Data: map[string]any{"channel_id": tc.channel}})
		if got := (<-h.events).DeviceID; got != tc.expected {
			t.Fatal("alarm mapped to wrong device")
		}
	}
	// 设备上报未知通道时，唯一父设备通道仍可归一化到配置设备。
	single := &Hub{events: make(chan model.Event, 1), configs: map[string]model.DeviceConfig{
		"front": {Protocol: model.ProtocolGB28181, GB28181DeviceID: "parent", GB28181Channel: "configured-channel", Enabled: true},
	}}
	single.Emit(model.Event{DeviceID: "parent", Type: model.EventGB28181Alarm, Data: map[string]any{"channel_id": "device-reported-channel"}})
	if got := (<-single.events).DeviceID; got != "front" {
		t.Fatalf("unique GB parent fallback mapped to %q", got)
	}
}

func TestGBVideoAlarmClassification(t *testing.T) {
	h := &Hub{events: make(chan model.Event, 1), configs: map[string]model.DeviceConfig{}}
	h.configs["front"] = model.DeviceConfig{Protocol: model.ProtocolGB28181, GB28181DeviceID: "parent", GB28181Channel: "video-1", Enabled: true}
	emit := func(channel, kind string) model.Event {
		h.Emit(model.Event{DeviceID: "parent", Type: model.EventGB28181Alarm, Data: map[string]any{"channel_id": channel, "native_type": kind}})
		return <-h.events
	}
	for _, kind := range []model.EventType{model.EventMotion, model.EventLineCross, model.EventAreaIntrusion, model.EventLoiter, model.EventVideoTamper} {
		got := emit("video-1", string(kind))
		if got.DeviceID != "front" || got.Type != kind || eventLabel(got) != "native" || got.Data["native_type"] != nil {
			t.Fatalf("incorrect classification %s", kind)
		}
	}
	if emit("unknown", "motion").Type != model.EventGB28181Alarm || emit("video-1", "human").Type != model.EventGB28181Alarm {
		t.Fatal("unverified alarm promoted")
	}
	h.configs["rear"] = model.DeviceConfig{Protocol: model.ProtocolGB28181, GB28181DeviceID: "parent", GB28181Channel: "video-2", Enabled: true}
	if e := emit("", "motion"); e.Type != model.EventGB28181Alarm || e.DeviceID != "parent" {
		t.Fatal("ambiguous alarm assigned to a channel")
	}
}

func TestSubstreamSelectionAndCleanup(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	calls := rejectRelay(t, s.hub)
	ctx := withAdmin(t.Context(), "test")
	hi, _ := apiCamera(t)
	lo, _ := apiCamera(t)
	cfg := model.DeviceConfig{ID: "door", Protocol: model.ProtocolXM, Enabled: true, RTSPURL: hi.LocalURL(), SubStreamURL: lo.LocalURL()}
	if err := s.hub.AddDevice(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	view := doRequest(t, s, "GET", "/api/v1/devices", header, "")
	if strings.Contains(view.Body.String(), "rtsp:") || !strings.Contains(view.Body.String(), "sub_stream_url") {
		t.Fatal("incorrect substream view")
	}
	for _, profile := range []string{"arbitrary", "sub", "main"} {
		r := doRequest(t, s, "POST", "/api/v1/devices/door/webrtc?profile="+profile+"&src=ignored", header, apiOffer(t))
		if profile == "arbitrary" {
			if r.Code != 400 || hi.Readers() != 0 || lo.Readers() != 0 {
				t.Fatal("invalid profile opened a camera")
			}
		} else if r.Code != 200 || lo.Readers() != 1 || profile == "sub" && hi.Readers() != 0 || profile == "main" && hi.Readers() != 1 {
			t.Fatalf("incorrect native selection for %s, status %d", profile, r.Code)
		}
	}
	if err := s.hub.DeleteDevice(ctx, "door"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("native device still contacted external relay")
	}
	until := time.Now().Add(time.Second)
	for hi.Readers()+lo.Readers() != 0 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if hi.Readers()+lo.Readers() != 0 {
		t.Fatal("device cleanup did not release cameras")
	}
}

type leasePlatform struct {
	protocol.GBPlatform
	calls  atomic.Int32
	source string
}

type alarmLeasePlatform struct {
	leasePlatform
	accepted time.Time
}

func (p *alarmLeasePlatform) AlarmAcceptedAt(string) time.Time { return p.accepted }

func TestGBMotionProofOnlyFromMatchedChannel(t *testing.T) {
	p := &alarmLeasePlatform{accepted: time.Now().Add(-time.Second)}
	cfg := model.DeviceConfig{ID: "hall", Protocol: model.ProtocolGB28181, GB28181DeviceID: "parent", GB28181Channel: "video", Enabled: true}
	a := protocol.NewGB28181Adapter(cfg, nil, nil)
	a.SetPlatform(p)
	h := &Hub{events: make(chan model.Event, 1), algorithms: algorithm.NewRegistry(nil),
		configs: map[string]model.DeviceConfig{"hall": cfg}, adapters: map[string]protocol.Adapter{"hall": a}}
	check := func(channel, kind string, at time.Time, want bool) {
		t.Helper()
		h.Emit(model.Event{Type: model.EventGB28181Alarm, DeviceID: "parent", Timestamp: at,
			Data: map[string]any{"channel_id": channel, "native_type": kind}})
		<-h.events
		observed, _ := h.algorithms.Coverage()
		if (len(observed["hall"]) > 0) != want || p.calls.Load() != 0 {
			t.Fatal("invalid native coverage or unexpected media request")
		}
	}
	check("unknown", "motion", time.Now(), false)
	check("video", "human", time.Now(), false)
	check("video", "motion", p.accepted.Add(-time.Second), false)
	h.Emit(model.Event{Type: model.EventGB28181Alarm, DeviceID: "parent", Timestamp: time.Now(), Data: map[string]any{"channel_id": "video", "native_type": "motion", "gb_stale": true}})
	received := <-h.events
	observed, _ := h.algorithms.Coverage()
	if received.Type != model.EventMotion || received.Data["gb_stale"] != nil || len(observed["hall"]) != 0 {
		t.Fatal("stale notification must remain an alarm without proving coverage")
	}
	check("video", "motion", time.Now(), true)
	p.accepted = time.Time{}
	check("video", "motion", time.Now(), false)
}

func (p *leasePlatform) SourceURL(context.Context, string) (string, error) {
	p.calls.Add(1)
	return p.source, nil
}

func TestGBStreamRefreshAfterIdle(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	hits := rejectRelay(t, s.hub)
	first, upstream := apiCamera(t)
	p := &leasePlatform{source: first.LocalURL()}
	s.hub.gbPlatform = p
	cfg := model.DeviceConfig{ID: "hall", Enabled: true, Protocol: model.ProtocolGB28181, GB28181Channel: "video"}
	if err := s.hub.AddDevice(withAdmin(t.Context(), "admin"), cfg); err != nil {
		t.Fatal(err)
	}
	if p.calls.Load() != 0 {
		t.Fatal("adding a channel must not start a stream")
	}
	n := s.hub.lookup("hall").(protocol.NativeProvider)
	if _, err := n.MediaInput(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	upstream.Close()
	second, _ := apiCamera(t)
	p.source = second.LocalURL()
	until := time.Now().Add(2 * time.Second)
	for p.calls.Load() < 2 && time.Now().Before(until) {
		_, _ = n.MediaInput(t.Context(), "main")
		time.Sleep(10 * time.Millisecond)
	}
	r := doRequest(t, s, "GET", "/api/v1/devices/hall/stream", header, "")
	if r.Code != 200 || hits.Load() != 0 || p.calls.Load() != 2 || second.Readers() != 1 {
		t.Fatal("did not re-open native GB source after disconnect")
	}
}

func TestSettingsFailureKeepsPreviousState(t *testing.T) {
	s, auth, dir := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	h := s.hub
	before, recorderBefore := h.Settings(), h.recorder.Config()
	blocked := filepath.Join(dir, "file")
	if err := os.WriteFile(blocked, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	h.settingsStore.path = filepath.Join(blocked, "settings.json")
	for path, body := range map[string]string{
		"algorithms":   `{"enabled":true,"model":"local-sound","confidence":0.8}`,
		"settings":     `{"record":{"max_gb":27,"days":3},"recording_path":"/new"}`,
		"events/rules": `{"rules":{"motion":false},"automation":true}`,
	} {
		rec := doRequest(t, s, "POST", "/api/v1/"+path, header, body)
		if rec.Code != 500 || strings.Contains(rec.Body.String(), dir) {
			t.Fatalf("write failure %s: %d", path, rec.Code)
		}
		if !reflect.DeepEqual(before, h.Settings()) || !reflect.DeepEqual(recorderBefore, h.recorder.Config()) || !h.ruleEnabled(model.EventMotion) {
			t.Fatalf("%s modified runtime on failed commit", path)
		}
	}
	h.settingsStore.path = filepath.Join(dir, "settings.json")
	for _, req := range [][2]string{
		{"events/rules", `{"rules":{"motion":false,"sound":true}}`},
		{"algorithms", `{"enabled":true,"model":"local-sound","confidence":0.8}`},
		{"settings", `{"record":{"max_gb":27,"days":3}}`},
	} {
		if rec := doRequest(t, s, "POST", "/api/v1/"+req[0], header, req[1]); rec.Code != 200 {
			t.Fatalf("save %s: %d", req[0], rec.Code)
		}
	}
	stored, err := h.settingsStore.load()
	if err != nil || stored == nil || stored.Record.MaxGB != 27 || !stored.Algorithms.Enabled || stored.Rules["motion"] || !stored.Rules["sound"] {
		t.Fatal("a partial update lost an existing setting")
	}
}

func TestDeviceEditKeepsOptionalConfig(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	cfg := model.DeviceConfig{ID: "d1", Protocol: model.ProtocolGB28181, RetentionDays: 19, MaxBytes: 7654321, MediaServerPlayPath: "/custom"}
	if err := s.hub.AddDevice(withAdmin(t.Context(), "admin"), cfg); err != nil {
		t.Fatal(err)
	}
	rec := doRequest(t, s, "PUT", "/api/v1/devices/d1", header, `{"name":"renamed","protocol":"gb28181"}`)
	if rec.Code != 200 {
		t.Fatalf("edit: %d", rec.Code)
	}
	got := s.hub.configs[cfg.ID]
	if got.Name != "renamed" || got.RetentionDays != cfg.RetentionDays || got.MaxBytes != cfg.MaxBytes || got.MediaServerPlayPath != cfg.MediaServerPlayPath {
		t.Fatal("optional fields lost on edit")
	}
}
