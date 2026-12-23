package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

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

func TestSubstreamSelectionAndCleanup(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	var signaled, registered, deleted string
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/api/webrtc":
			signaled = q.Get("src")
			_, _ = w.Write([]byte("v=0"))
		case r.Method == "PATCH":
			if strings.HasSuffix(q.Get("src"), "/alternate") {
				registered = q.Get("name")
			}
		case r.Method == "DELETE":
			deleted = q.Get("src")
		default:
			w.WriteHeader(400)
		}
	}))
	defer relay.Close()
	s.hub.go2rtc = &protocol.Go2RTCClient{HTTP: relay.Client(), BaseURL: relay.URL, MemoryOnly: true}
	ctx := withAdmin(t.Context(), "test")
	cfg := model.DeviceConfig{ID: "door", Protocol: model.ProtocolXM, RTSPURL: "rtsp://example.invalid/main", SubStreamURL: "rtsp://example.invalid/alternate", Enabled: true}
	if err := s.hub.AddDevice(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	view := doRequest(t, s, "GET", "/api/v1/devices", header, "")
	if strings.Contains(view.Body.String(), "example.invalid") || !strings.Contains(view.Body.String(), "sub_stream_url") {
		t.Fatal("incorrect substream view")
	}
	offer := "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=recvonly\r\n"
	for _, tc := range []struct {
		profile, name string
		code          int
	}{{"sub", subStreamName("door"), 200}, {"main", "door", 200}, {"arbitrary", "", 400}} {
		signaled = ""
		rec := doRequest(t, s, "POST", "/api/v1/devices/door/webrtc?profile="+tc.profile+"&src=ignored", header, offer)
		if rec.Code != tc.code || signaled != tc.name {
			t.Errorf("%s: %d, src %s", tc.profile, rec.Code, signaled)
		}
	}
	if err := s.hub.DeleteDevice(ctx, "door"); err != nil {
		t.Fatal(err)
	}
	if registered != subStreamName("door") || deleted != registered {
		t.Fatal("substream was not registered and removed")
	}
}

type leasePlatform struct {
	protocol.GBPlatform
	calls atomic.Int32
}

func (p *leasePlatform) SourceURL(context.Context, string) (string, error) {
	if p.calls.Add(1) == 1 {
		return "http://127.0.0.1/first", nil
	}
	return "http://127.0.0.1/second", nil
}

func TestGBStreamRefreshAfterIdle(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	var refreshed atomic.Bool
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && r.URL.Query().Get("src") == "http://127.0.0.1/second" {
			refreshed.Store(true)
		}
	}))
	defer relay.Close()
	s.hub.go2rtc = &protocol.Go2RTCClient{BaseURL: relay.URL, HTTP: relay.Client(), MemoryOnly: true}
	p := &leasePlatform{}
	s.hub.gbPlatform = p
	cfg := model.DeviceConfig{ID: "hall", Enabled: true, Protocol: model.ProtocolGB28181, GB28181Channel: "video"}
	if err := s.hub.AddDevice(withAdmin(t.Context(), "admin"), cfg); err != nil {
		t.Fatal(err)
	}
	if p.calls.Load() != 0 {
		t.Fatal("adding a channel must not start a stream")
	}
	for range 2 {
		rec := doRequest(t, s, "GET", "/api/v1/devices/hall/stream", header, "")
		if rec.Code != 200 {
			t.Fatalf("play: %d", rec.Code)
		}
	}
	if !refreshed.Load() {
		t.Fatal("stale GB source retained")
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
