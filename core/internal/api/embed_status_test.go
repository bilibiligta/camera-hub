package api

import (
	"camera-hub/internal/model"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbedPlatformStatus(t *testing.T) {
	s, _, dir := newTestServer(t)
	defer s.hub.Close()
	mgr, err := NewEmbedTokenManager(filepath.Join(dir, "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.SetEmbedTokens(mgr)
	issue := func(feature string) string {
		_, plain := createTestToken(t, mgr, []string{feature}, []string{"127.0.0.1"}, []string{"included-id"}, 0)
		return plain
	}
	live, token := issue(EmbedFeatureLive), issue(EmbedFeatureStatus)
	h := s.hub
	h.devices["included-id"] = &model.Device{ID: "included-id", Name: "private-label", Enabled: true, Protocol: model.ProtocolONVIF, MediaInputs: 1, MediaReaders: 2, StreamReady: true}
	h.devices["excluded-id"] = &model.Device{ID: "excluded-id", Enabled: true, Protocol: model.ProtocolGB28181, MediaReaders: 7, StreamReady: true}
	h.recentEvents = []model.Event{{DeviceID: "included-id", Data: map[string]any{"name": "private-event"}}, {DeviceID: "excluded-id"}}
	h.algorithmConfig.Targets = map[string][]string{"included-id": {"local-motion"}, "excluded-id": {"local-human"}}
	const path = "/api/v1/embed/status"
	if embedRequest(s, "GET", path, live, "127.0.0.1").Code != 403 ||
		embedRequest(s, "POST", path, token, "127.0.0.1").Code != 405 ||
		embedRequest(s, "GET", path, token, "127.0.0.2").Code == 200 ||
		embedRequest(s, "GET", "/api/v1/embed/devices", token, "127.0.0.1").Code != 403 {
		t.Fatal("status must be a separate read-only grant")
	}
	w := embedRequest(s, "GET", path, token, "127.0.0.1")
	data := map[string]any{}
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &data) != nil {
		t.Fatal("invalid status response")
	}
	for k, v := range map[string]int{"cameras_enabled": 1, "gb_cameras": 0, "onvif_cameras": 1, "stream_ready": 1, "media_inputs": 1, "media_readers": 2, "algorithms_selected": 1, "recent_events": 1, "recording": 0, "transcode_active": 0} {
		if data[k] != float64(v) {
			t.Errorf("wrong scoped metric %s", k)
		}
	}
	for key, v := range data {
		switch v.(type) {
		case float64, bool:
		case string:
			if key != "ai_startup" {
				t.Errorf("unexpected string %s", key)
			}
		default:
			t.Fatal("unexpected non-scalar value")
		}
	}
	for _, value := range []string{dir, "included-id", "excluded-id", "private-label", "private-event", token} {
		if strings.Contains(w.Body.String(), value) {
			t.Fatal("status leaked a private field")
		}
	}
}
