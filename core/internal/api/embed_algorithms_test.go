package api

import (
	"camera-hub/internal/model"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestEmbedAlgorithmPair(t *testing.T) {
	t.Setenv("CAMERA_HUB_CRY_SOCKET", "")
	t.Setenv("CAMERA_HUB_VISION_SOCKET", "")
	s, auth, dir := newTestServer(t)
	defer s.hub.Close()
	admin := adminHeader(t, auth)
	mgr, err := NewEmbedTokenManager(filepath.Join(dir, "embed.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.SetEmbedTokens(mgr)
	h := s.hub
	for _, id := range []string{"one", "two"} {
		h.devices[id] = &model.Device{ID: id, Enabled: true, Protocol: model.ProtocolRTSP}
	}
	h.devices["one"].Capabilities.Audio = true
	_, token := createTestToken(t, mgr, []string{EmbedFeatureAnalysisControl}, []string{"127.0.0.1"}, []string{"one"}, 0)
	_, view := createTestToken(t, mgr, []string{EmbedFeatureLive}, []string{"127.0.0.1"}, []string{"one"}, 0)
	const base = "/api/v1/embed/devices/"
	const route = "/api/v1/embed/algorithms"
	const one = base + "one/algorithms/"
	get := func() map[string]analysisState {
		w := embedRequest(s, "GET", route, token, "127.0.0.1")
		var snapshot struct {
			Devices analysisDevices `json:"devices"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &snapshot) != nil || len(snapshot.Devices) != 1 || len(snapshot.Devices["one"]) != 6 {
			t.Fatalf("snapshot scope %d", w.Code)
		}
		return snapshot.Devices["one"]
	}
	put := func(path, body string) int {
		req := httptest.NewRequest("PUT", path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		return w.Code
	}
	if embedRequest(s, "GET", route, view, "127.0.0.1").Code != 403 || put(base+"two/algorithms/local-motion", `{"enabled":true}`) != 403 || put(one+"unknown", `{"enabled":true}`) != 400 || put(one+"local-motion", "{}") != 400 {
		t.Fatal("authorization or validation")
	}
	post := func(body string) int { return doRequest(t, s, "POST", "/api/v1/algorithms", admin, body).Code }
	if post(`{"enabled":true,"targets":{"one":["local-motion"],"two":["local-motion"]}}`) != 200 {
		t.Fatal("platform save")
	}
	if !get()["local-motion"].Enabled {
		t.Fatal("web to HA")
	}
	rev := h.AlgorithmSettings()["revision"].(string)
	if put(one+"local-motion", `{"enabled":false}`) != 200 || get()["local-motion"].Enabled {
		t.Fatal("clear one")
	}
	if post(`{"enabled":true,"targets":{},"revision":"`+rev+`"}`) != 409 {
		t.Fatal("stale save")
	}
	if len(h.algorithmConfig.Targets["two"]) != 1 {
		t.Fatal("other device changed")
	}
	if post(`{"enabled":true,"targets":{}}`) != 200 {
		t.Fatal("empty explicit selection")
	}
	var wg sync.WaitGroup
	for _, kind := range []string{"local-motion", "local-cry", "local-face"} {
		wg.Go(func() {
			if put(one+kind, `{"enabled":true}`) != 200 {
				t.Error("concurrent set")
			}
		})
	}
	wg.Wait()
	a := get()
	if a["local-cry"].Status != "unavailable" || a["local-face"].Status != "unavailable" || !a["local-motion"].Enabled {
		t.Fatal("runtime differs from switch")
	}
	if post(`{"enabled":true,"targets":{"one":["local-cry","local-face"]}}`) != 200 {
		t.Fatal("preserving offline models must not block other edits")
	}
	for _, kind := range []string{"local-cry", "local-face"} {
		if put(one+kind, `{"enabled":false}`) != 200 {
			t.Fatal("clear")
		}
	}
	saved, err := h.settingsStore.load()
	if err != nil || saved.Algorithms.Targets == nil || len(saved.Algorithms.Targets) != 0 || !saved.Algorithms.Enabled {
		t.Fatal("empty selection not persisted")
	}
}
