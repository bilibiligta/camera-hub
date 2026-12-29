package algorithm

import (
	"encoding/json"
	"fmt"
	"slices"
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

func TestNativeMotionProofSurvivesRoutineSync(t *testing.T) {
	t.Setenv("CAMERA_HUB_VISION_SOCKET", "configured")
	synctest.Test(t, func(t *testing.T) {
		reg, _ := activeRegistry(t)
		reg.SetEnabledInternal(true)
		cfg := selectedFallback(t, `{}`)
		inputs := make(map[string]Input)
		var first *reconnectingSource
		for i := range 5 {
			id := fmt.Sprintf("cam%d", i)
			s := &reconnectingSource{fakeSource: camera(id, model.ProtocolONVIF)}
			if i == 0 {
				first = s
			}
			inputs[id] = Input{Device: s.Device(), Adapter: s, Relay: s}
			cfg.Targets[id] = []string{"local-human", "local-motion", "local-sound"}
		}
		out := make(chan model.Event, 64)
		syncJobs := func() {
			reg.Sync(t.Context(), inputs, cfg, out)
			synctest.Wait()
		}
		syncJobs()
		if reg.Scheduled() != 15 || first.registrationCount() != 2 {
			t.Fatal("expected one video job and one audio job per camera")
		}
		for range 54 {
			first.sendEvent(model.Event{Type: model.EventMotion, Data: map[string]any{"subscription_epoch": uint64(0)}})
			synctest.Wait()
			syncJobs()
			observed, local := reg.Coverage()
			if !slices.Equal(observed["cam0"], []model.EventType{model.EventMotion}) ||
				!slices.Equal(local["cam0"], []string{"local-human", "local-sound"}) || len(local["cam1"]) != 3 {
				t.Fatal("routine sync lost native proof or affected another camera")
			}
		}
		if len(out) != 54 || first.subscriptionCount() != 1 || first.exitCount() != 1 {
			t.Fatal("stable motion notifications restarted jobs")
		}
		first.epoch.Add(1)
		if epochs := reg.NativeEpochs(); len(epochs) != 5 || epochs["cam0"] != 1 || epochs["cam1"] != 0 {
			t.Fatal("subscription generations missing")
		}
		if !reg.RefreshCoverage() {
			t.Fatal("reading epochs hid reconnect")
		}
		syncJobs()
		observed, local := reg.Coverage()
		if len(observed) != 0 || len(local["cam0"]) != 3 {
			t.Fatal("reconnection did not restore motion")
		}
	})
}

func (s *reconnectingSource) EventEpoch() uint64 { return s.epoch.Load() }

func TestLegacySelectionRespectsNativeCoverage(t *testing.T) {
	for _, devices := range []string{"", "a"} {
		t.Run("devices="+devices, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reg, _ := activeRegistry(t)
				reg.SetEnabledInternal(true)
				a := &reconnectingSource{fakeSource: camera("a", model.ProtocolONVIF)}
				b := camera("b", model.ProtocolONVIF)
				in := inputsFor(b)
				in["a"] = Input{Device: a.Device(), Adapter: a, Relay: a}
				cfg := model.AlgorithmConfig{Enabled: true, Model: "local-motion,local-sound", Devices: devices}
				out := make(chan model.Event, 2)
				syncJobs := func() {
					reg.Sync(t.Context(), in, cfg, out)
					synctest.Wait()
				}
				syncJobs()
				a.sendEvent(model.Event{Type: model.EventMotion})
				synctest.Wait()
				syncJobs()
				_, local := reg.Coverage()
				if !slices.Equal(local["a"], []string{"local-sound"}) || a.exitCount() != 1 || a.registrationCount() != 2 {
					t.Fatal("legacy motion decoder retained after native motion")
				}
				a.sendEvent(model.Event{Type: model.EventSound})
				synctest.Wait()
				if a.exitCount() != 2 || len(out) != 2 {
					t.Fatal("native sound did not release the remaining decoder")
				}
				a.epoch.Add(1)
				if observed, _ := reg.Coverage(); len(observed["a"]) != 0 {
					t.Fatal("status attributed old coverage to the new subscription")
				}
				if !reg.RefreshCoverage() {
					t.Fatal("status read consumed the fallback restart signal")
				}
				syncJobs()
				if a.registrationCount() != 4 || a.subscriptionCount() != 1 {
					t.Fatal("subscription change did not restore both selections")
				}
				if devices == "" && b.registrationCount() != 2 || devices != "" && b.registrationCount() != 0 {
					t.Fatal("changed selection on another device")
				}
			})
		})
	}
}

type statusSource struct {
	*fakeSource
	retrying atomic.Bool
}

func (s *statusSource) EventStatus() string {
	if s.retrying.Load() {
		return "retrying"
	}
	return "subscribed"
}

func TestNativeDisconnectWhileHubBlocked(t *testing.T) {
	t.Setenv("CAMERA_HUB_CRY_SOCKET", "configured")
	synctest.Test(t, func(t *testing.T) {
		reg, _ := activeRegistry(t)
		reg.SetEnabledInternal(true)
		s := &statusSource{fakeSource: camera("xm", model.ProtocolXM)}
		in := map[string]Input{"xm": {Device: s.Device(), Adapter: s, Relay: s}}
		cfg := selectedFallback(t, `{"xm":["local-cry","local-sound"]}`)
		out := make(chan model.Event, 1)
		reg.Sync(t.Context(), in, cfg, out)
		synctest.Wait()
		s.sendEvent(model.Event{Type: model.EventSound})
		synctest.Wait()
		_, local := reg.Coverage()
		if !slices.Equal(local["xm"], []string{"local-cry"}) {
			t.Fatal("ordinary sound must not suppress cry detection")
		}
		s.sendEvent(model.Event{Type: model.EventBabyCry})
		synctest.Wait()
		s.retrying.Store(true)
		if observed, _ := reg.Coverage(); len(observed["xm"]) != 0 {
			t.Fatal("disconnected subscription still advertised coverage")
		}
		if !reg.RefreshCoverage() {
			t.Fatal("disconnect was hidden by a blocked event delivery")
		}
		reg.Sync(t.Context(), in, cfg, out)
		synctest.Wait()
		<-out
		synctest.Wait()
		native, local := reg.Coverage()
		if len(native) != 0 || !slices.Equal(local["xm"], []string{"local-cry", "local-sound"}) ||
			s.registrationCount() != 3 || s.exitCount() != 1 || len(out) != 1 {
			t.Fatal("late event interrupted selected audio fallbacks")
		}
	})
}

func TestNativeBacklogAcrossReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg, _ := activeRegistry(t)
		reg.SetEnabledInternal(true)
		sources := make([]*fakeSource, 10)
		for i := range sources {
			sources[i] = camera(fmt.Sprintf("cam%d", i), model.ProtocolONVIF)
		}
		a := &reconnectingSource{fakeSource: sources[0]}
		in := inputsFor(sources...)
		in["cam0"] = Input{Device: a.Device(), Adapter: a, Relay: a}
		cfg := selectedFallback(t, `{"cam0":["local-motion","local-sound"],"cam1":["local-motion"]}`)
		out := make(chan model.Event)
		sync := func() {
			reg.Sync(t.Context(), in, cfg, out)
			synctest.Wait()
		}
		sync()
		send := func(kind model.EventType) {
			a.sendEvent(model.Event{Type: kind, Data: map[string]any{"subscription_epoch": a.EventEpoch()}})
			synctest.Wait()
		}
		// First event blocks on the Hub. The second remains queued inside the adapter.
		send(model.EventMotion)
		send(model.EventSound)
		a.epoch.Add(1)
		sync()
		for _, kind := range []model.EventType{model.EventMotion, model.EventSound} {
			e := <-out
			if e.Type != kind || e.DeviceID != "cam0" || len(e.Data) != 1 || e.Data["source"] != "onvif" {
				t.Fatal("delayed notification was lost or exposed subscription state")
			}
		}
		synctest.Wait()
		sync()
		native, local := reg.Coverage()
		if len(native) != 0 || !slices.Equal(local["cam0"], []string{"local-motion", "local-sound"}) {
			t.Fatal("previous subscription suppressed current fallbacks")
		}
		send(model.EventMotion)
		<-out
		synctest.Wait()
		sync()
		native, local = reg.Coverage()
		if !slices.Equal(native["cam0"], []model.EventType{model.EventMotion}) ||
			!slices.Equal(local["cam0"], []string{"local-sound"}) ||
			!slices.Equal(local["cam1"], []string{"local-motion"}) || len(local) != 2 || reg.Scheduled() != 12 {
			t.Fatal("current proof affected the wrong model or camera")
		}
		for _, source := range sources[2:] {
			if source.registrationCount() != 0 {
				t.Fatal("reconnect activated an unselected camera")
			}
		}
	})
}

func TestClosedSubscriptionRestoresFallbackBeforeRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg, _ := activeRegistry(t)
		reg.SetEnabledInternal(true)
		s := camera("door", model.ProtocolXM)
		cfg := selectedFallback(t, `{"door":["local-motion","local-sound"]}`)
		out := make(chan model.Event, 1)
		syncJobs := func() {
			reg.Sync(t.Context(), inputsFor(s), cfg, out)
			synctest.Wait()
		}
		syncJobs()
		s.sendEvent(model.Event{Type: model.EventMotion})
		synctest.Wait()
		if s.exitCount() != 1 {
			t.Fatal("native motion did not release the decoder")
		}
		s.closeEvents()
		synctest.Wait()
		if !reg.RefreshCoverage() {
			t.Fatal("closed subscription did not request fallback")
		}
		syncJobs()
		native, local := reg.Coverage()
		if len(native) != 0 || !slices.Equal(local["door"], []string{"local-motion", "local-sound"}) ||
			s.registrationCount() != 3 || s.subscriptionCount() != 1 || s.exitCount() != 1 {
			t.Fatal("fallback waited for a new subscription or restarted unaffected audio")
		}
	})
}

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
