package api

import (
	"camera-hub/internal/model"
	"testing"
	"time"
)

func TestEventDedupPreservesSourceAndChannel(t *testing.T) {
	s, _, _ := newTestServer(t)
	h := s.hub
	events := h.Subscribe(t.Context())
	go h.eventLoop(t.Context())
	for _, data := range []map[string]any{
		{"channel": 1, "source": "onvif"},
		{"channel": 1, "source": "onvif"},
		{"channel": 2, "source": "onvif"},
		{"detector": "local-motion"},
		{"detector": "local-motion"},
	} {
		h.Emit(model.Event{DeviceID: "cam", Type: model.EventMotion, Data: data})
	}
	h.Emit(model.Event{DeviceID: "cam", Type: model.EventBabyCry, Data: map[string]any{"detector": "local-cry"}})
	for i := 0; i < 4; i++ {
		select {
		case e := <-events:
			if (i < 2 && e.Data["channel"] != i+1) || (i == 2 && e.Data["detector"] != "local-motion") || (i == 3 && e.Data["source"] != "local-model") {
				t.Fatalf("incorrect notification at %d", i)
			}
		case <-time.After(time.Second):
			t.Fatal("lost event")
		}
	}
}
