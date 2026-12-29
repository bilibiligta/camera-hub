package api

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"

	"camera-hub/internal/model"
)

func TestVisionOptIn(t *testing.T) {
	server, auth, _ := newTestServer(t)
	defer server.hub.Close()
	header := adminHeader(t, auth)
	server.hub.devices["room"] = &model.Device{ID: "room", Enabled: true}
	const endpoint = "/api/v1/algorithms"
	const human = `{"enabled":true,"targets":{"room":["local-human"]}}`
	post := func(raw string) int {
		return doRequest(t, server, http.MethodPost, endpoint, header, raw).Code
	}
	t.Setenv("CAMERA_HUB_VISION_SOCKET", "")
	if status := post(human); status != 400 {
		t.Fatalf("unavailable model accepted, status %d", status)
	}
	path := filepath.Join(t.TempDir(), "v")
	t.Setenv("CAMERA_HUB_VISION_SOCKET", path)
	if status := post(human); status != 200 {
		t.Fatalf("built-in detector unavailable while worker starts: %d", status)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip("Unix socket unavailable", err)
	}
	defer l.Close()
	t.Setenv("CAMERA_HUB_VISION_SOCKET", path)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			var request [5]byte
			if _, err := io.ReadFull(c, request[:]); err == nil && request == [5]byte{'C', 'H', 'V', '1', 0} {
				_, _ = c.Write([]byte{'C', 'H', 'V', '1', 1})
				_ = binary.Write(c, binary.LittleEndian, [3]float32{-1, -1, -1})
			}
			c.Close()
		}
	}()
	var view struct {
		Vision map[string]bool `json:"vision_available"`
	}
	r := doRequest(t, server, http.MethodGet, endpoint, header, "")
	if json.Unmarshal(r.Body.Bytes(), &view) != nil || !view.Vision["local-human"] || view.Vision["local-face"] || view.Vision["local-baby-cover"] {
		t.Fatal("status did not reflect worker capabilities")
	}
	if post(`{"enabled":true,"model":"local-human"}`) != 400 || post(`{"enabled":true,"targets":{"room":["local-face"]}}`) != 400 ||
		post(`{"enabled":true,"targets":{"room":["local-baby-cover"]}}`) != 400 || post(human) != 200 {
		t.Fatal("expected only the explicitly assigned, available video model to be accepted")
	}
}

func TestAlgorithmTargetsPersistWithoutCrossProduct(t *testing.T) {
	server, auth, dir := newTestServer(t)
	defer server.hub.Close()
	header := adminHeader(t, auth)
	for _, id := range []string{"door", "room", "other", "disabled"} {
		caps := model.Capabilities{Audio: id == "room"}
		server.hub.configs[id] = model.DeviceConfig{ID: id, Enabled: id != "disabled", Capabilities: caps}
		server.hub.devices[id] = &model.Device{ID: id, Enabled: id != "disabled", Capabilities: caps}
	}
	const endpoint = "/api/v1/algorithms"
	const body = `{"enabled":true,"targets":{"door":["local-motion"],"room":["local-sound","local-sound"]},"confidence":0.65}`
	rec := doRequest(t, server, http.MethodPost, endpoint, header, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("per-camera motion and sound should coexist without requiring audio on door, status %d", rec.Code)
	}
	want := map[string][]string{"door": {"local-motion"}, "room": {"local-sound"}}
	check := func(data []byte) {
		t.Helper()
		var result struct {
			Targets  map[string][]string `json:"targets"`
			Observed map[string][]string `json:"native_observed"`
			Local    map[string][]string `json:"local_scheduled"`
		}
		if err := json.Unmarshal(data, &result); err != nil || !reflect.DeepEqual(result.Targets, want) || result.Observed == nil || result.Local == nil {
			t.Fatalf("lost target selection or runtime coverage: %v", err)
		}
	}
	check(rec.Body.Bytes())
	for _, invalid := range []string{
		`{"enabled":true,"targets":{},"model":"local-motion"}`,
		`{"enabled":true,"targets":{"door":["local-sound"]}}`,
		`{"enabled":true,"targets":{"other":["unknown"]}}`,
		`{"enabled":true,"targets":{"disabled":["local-motion"]}}`,
		`{"enabled":true,"targets":{"missing":["local-motion"]}}`,
		`{"enabled":true,"targets":{"room":[]}}`,
		`{"enabled":true,"model":"local-motion"}`,
	} {
		if r := doRequest(t, server, http.MethodPost, endpoint, header, invalid); r.Code < 400 || r.Code >= 500 {
			t.Fatalf("invalid or widening assignment accepted, status %d", r.Code)
		}
	}
	cfg := model.DefaultConfig()
	cfg.SettingsFile = filepath.Join(dir, "settings.json")
	cfg.DevicesFile = filepath.Join(dir, "devices.json")
	restarted, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	saved, err := json.Marshal(restarted.AlgorithmSettings())
	if err != nil {
		t.Fatal(err)
	}
	check(saved)
	// A saved empty object must never round-trip into legacy "all cameras".
	rec = doRequest(t, server, http.MethodPost, endpoint, header, `{"enabled":false,"targets":{}}`)
	stored, err := server.hub.settingsStore.load()
	if rec.Code != http.StatusOK || err != nil || stored == nil {
		t.Fatal("failed to clear local selection")
	}
	encoded, _ := json.Marshal(stored.Algorithms)
	var decoded struct {
		Targets map[string][]string `json:"targets"`
	}
	if json.Unmarshal(encoded, &decoded) != nil || decoded.Targets == nil || len(decoded.Targets) != 0 {
		t.Fatal("empty assignment became an implicit global selection")
	}
}
