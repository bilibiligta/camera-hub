package algorithm

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"camera-hub/internal/model"
)

func selectedFallback(t *testing.T, targets string) model.AlgorithmConfig {
	t.Helper()
	cfg := model.AlgorithmConfig{Enabled: true, Model: "local-motion,local-sound"}
	if err := json.Unmarshal([]byte(`{"targets":`+targets+`}`), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

type reconnectingSource struct {
	*fakeSource
	epoch atomic.Uint64
}

func (s *reconnectingSource) EventEpoch() uint64 { return s.epoch.Load() }

func TestSubscriptionResetRestoresOnlyExplicitFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg, _ := activeRegistry(t)
		reg.SetEnabledInternal(true)
		a := &reconnectingSource{fakeSource: camera("door", model.ProtocolONVIF)}
		b := camera("hall", model.ProtocolXM)
		in := inputsFor(a.fakeSource, b)
		in["door"] = Input{Device: a.Device(), Adapter: a, Relay: a}
		out := make(chan model.Event, 8)
		cfg := selectedFallback(t, `{"door":["local-motion"]}`)
		sync := func() {
			reg.Sync(t.Context(), in, cfg, out)
			synctest.Wait()
		}
		sync()
		a.sendEvent(model.Event{Type: model.EventMotion})
		synctest.Wait()
		if a.exitCount() != 1 {
			t.Fatal("native report did not suppress motion")
		}
		a.epoch.Add(1) // ONVIF renew failed and a new PullPoint is required.
		sync()
		if a.registrationCount() != 2 || b.registrationCount() != 0 {
			t.Fatal("connection change retained stale proof or expanded fallback")
		}
		a.sendEvent(model.Event{Type: model.EventMotion})
		synctest.Wait()
		a.closeEvents()
		synctest.Wait()
		sync()
		if a.registrationCount() != 3 || b.registrationCount() != 0 {
			t.Fatal("source channel close did not invalidate native proof")
		}
	})
}

func TestNativeFirstTenCameras(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg, _ := activeRegistry(t)
		reg.SetEnabledInternal(true)
		out := make(chan model.Event, 32)
		sources := make([]*fakeSource, 10)
		for i := range sources {
			sources[i] = camera(fmt.Sprintf("cam%d", i), model.ProtocolONVIF)
		}
		sources[1].setAudio(false)
		sync := func(targets string) {
			reg.Sync(t.Context(), inputsFor(sources...), selectedFallback(t, targets), out)
			synctest.Wait()
		}
		sync(`{}`)
		for _, s := range sources {
			if s.subscriptionCount() != 1 || s.registrationCount() != 0 {
				t.Fatal("native-only camera started local decoding or missed its subscription")
			}
		}
		sync(`{"cam0":["local-sound"],"cam1":["local-motion"]}`)
		if reg.Scheduled() != 12 || sources[0].registrationCount() != 1 || sources[1].registrationCount() != 1 {
			t.Fatalf("two selected camera/model pairs should add two jobs, got %d total", reg.Scheduled())
		}
		for _, s := range sources[2:] {
			if s.registrationCount() != 0 {
				t.Fatal("other cameras unexpectedly started decoding")
			}
		}
		sync(`{"cam1":["local-motion"]}`)
		if sources[0].exitCount() != 1 || sources[1].registrationCount() != 1 || sources[1].exitCount() != 0 {
			t.Fatal("removing one target disturbed an unchanged analysis")
		}
		sync(`{}`)
		if reg.Scheduled() != 10 || sources[1].exitCount() != 1 {
			t.Fatal("an empty selection should retain only the ten native subscriptions")
		}
	})
}

func TestNativeProofStopsOnlyMatchingFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg, _ := activeRegistry(t)
		reg.SetEnabledInternal(true)
		door, hall := camera("door", model.ProtocolONVIF), camera("hall", model.ProtocolXM)
		out := make(chan model.Event, 8)
		cfg := selectedFallback(t, `{"door":["local-motion","local-sound"],"hall":["local-motion"]}`)
		sync := func() {
			reg.Sync(t.Context(), inputsFor(door, hall), cfg, out)
			synctest.Wait()
		}
		sync()
		door.sendEvent(model.Event{Type: model.EventHuman})
		door.sendEvent(model.Event{DeviceID: "hall", Type: model.EventMotion})
		synctest.Wait()
		if door.exitCount() != 0 || hall.exitCount() != 0 || len(out) != 1 {
			t.Fatal("unrelated or mismatched evidence disabled a detector")
		}
		door.sendEvent(model.Event{Type: model.EventMotion})
		synctest.Wait()
		if door.exitCount() != 1 || hall.exitCount() != 0 || len(out) != 2 {
			t.Fatal("native motion must stop only the matching local job and still be delivered")
		}
		sync()
		if reg.Scheduled() != 4 || door.registrationCount() != 2 || door.subscriptionCount() != 1 {
			t.Fatal("resync discarded live native evidence or restarted unrelated work")
		}
		door = camera("door", model.ProtocolONVIF)
		sync()
		if door.registrationCount() != 2 || reg.Scheduled() != 5 {
			t.Fatal("a replacement inherited native proof from the old camera")
		}
	})
}
