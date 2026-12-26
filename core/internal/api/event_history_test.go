package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

func TestEventHistoryRestoreNoReplay(t *testing.T) {
	s, _, dir := newTestServer(t)
	cfg := s.hub.config
	s.hub.Start(t.Context())
	done := s.hub.Subscribe(t.Context())
	when := time.Now().Add(-2 * time.Hour).UTC()
	s.hub.Emit(model.Event{DeviceID: "north", Timestamp: when, Type: model.EventMotion, Data: map[string]any{"source": "onvif", "channel": 4, "message": "private_sample", "image": []byte("private_sample")}})
	s.hub.Emit(model.Event{DeviceID: "north", Timestamp: when, Type: model.EventMotion, Data: map[string]any{"detector": "local-motion", "score": .73}})
	for range 2 {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("live events missing")
		}
	}
	if err := s.hub.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "events.db")
	if st, err := os.Stat(file); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0) {
		t.Fatal("event database missing or not private")
	}
	h, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	push := h.Subscribe(t.Context())
	h.Start(t.Context())
	got := h.RecentEvents()
	if len(got) != 2 || got[0].Data["source"] != "onvif" || got[1].Data["detector"] != "local-motion" || got[1].Data["score"] != .73 {
		t.Fatalf("restored %d events or incorrect order", len(got))
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "private_sample") {
		t.Fatal("free text or image was persisted")
	}
	select {
	case <-push:
		t.Fatal("startup emitted historical notification")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestEventHistoryFiltersAndCursor(t *testing.T) {
	s, _, _ := newTestServer(t)
	defer s.hub.Close()
	s.hub.Start(t.Context())
	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for i := range 11 {
		stamp := base.Add(time.Duration(i/3) * time.Hour)
		device := "one"
		data := map[string]any{"source": "onvif", "channel": i}
		if i == 3 {
			device = "two"
		}
		if i == 4 {
			data = map[string]any{"detector": "local-motion"}
		}
		s.hub.rememberEvent(model.Event{DeviceID: device, Type: model.EventMotion, Timestamp: stamp, Data: data})
	}
	query := func(params string, code int) historyPage {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleEventList(w, httptest.NewRequest(http.MethodGet, "/api/v1/events/list?history=1&"+params, nil))
		if w.Code != code {
			t.Fatalf("expected %d got %d", code, w.Code)
		}
		var p historyPage
		if code == 200 && json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatal("bad history json")
		}
		return p
	}
	f := "device_id=one&type=motion&source=native&start=2026-01-02T01:00:00Z&end=2026-01-02T02:00:00Z&limit=2"
	first := query(f, 200)
	if len(first.Events) != 2 || first.Next == "" || first.Events[0].Data["channel"] != float64(8) {
		t.Fatalf("first page count %d", len(first.Events))
	}
	next := query(f+"&before="+first.Next, 200)
	if len(next.Events) != 2 || next.Next != "" || next.Events[0].Data["channel"] != float64(6) || next.Events[1].Data["channel"] != float64(5) {
		t.Fatal("cursor skipped or repeated an equal timestamp")
	}
	if local := query("source=local", 200); len(local.Events) != 1 {
		t.Fatal("wrong source filter")
	}
	for _, bad := range []string{"before=abc", "limit=50000", "limit=-1", "source=text", "start=abc", "end=2026-01-01T00:00:00Z&start=2026-01-03T00:00:00Z", "type=unknown"} {
		query(bad, 400)
	}
}

func TestHistoryRetentionAndUnavailableStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	store, err := openEventHistory(path, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	for i := range 7 {
		err := store.append(model.Event{DeviceID: fmt.Sprint(i), Type: model.EventHuman, Timestamp: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
	}
	page, err := store.list(context.Background(), historyQuery{limit: 10})
	if err != nil || len(page.Events) != 3 || page.Events[2].DeviceID != "4" {
		t.Fatal("retention did not preserve most recent events")
	}
	store.close()
	if _, err := store.list(t.Context(), historyQuery{limit: 10}); err == nil {
		t.Fatal("closed database reported healthy")
	}
	if err := store.append(model.Event{}); err == nil {
		t.Fatal("closed database accepted event")
	}
}
