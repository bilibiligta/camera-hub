package algorithm

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
)

type fakeSource struct {
	device        model.Device
	events        chan model.Event
	subscriptions []context.Context
	registrations []context.Context
	exited        int
}

func camera(id string, p model.Protocol) *fakeSource {
	return &fakeSource{
		device: model.Device{ID: id, Protocol: p, Enabled: true, Capabilities: model.Capabilities{Events: true, Audio: true}},
		events: make(chan model.Event, 8),
	}
}

func (s *fakeSource) Device() *model.Device { return &s.device }
func (s *fakeSource) Events(ctx context.Context) (<-chan model.Event, error) {
	s.subscriptions = append(s.subscriptions, ctx)
	return s.events, nil
}

func (s *fakeSource) RelayURL(id string) (string, error) {
	return "rtsp://127.0.0.1:8554/" + id, nil
}

func (s *fakeSource) StreamURL(ctx context.Context) (string, error) {
	s.registrations = append(s.registrations, ctx)
	<-ctx.Done()
	s.exited++
	return "", ctx.Err()
}

func inputsFor(sources ...*fakeSource) map[string]Input {
	in := make(map[string]Input)
	for _, s := range sources {
		in[s.device.ID] = Input{Device: &s.device, Adapter: s, Relay: s}
	}
	return in
}

func activeRegistry(t *testing.T) (*Registry, context.Context) {
	t.Helper()
	admin := control.WithHumanSession(t.Context(), "operator", model.RoleAdmin)
	safety := control.NewSafetyState()
	if err := safety.SetAutomation(admin, true); err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(safety)
	t.Cleanup(r.CloseAll)
	return r, admin
}

func TestIndependentDeviceSubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := activeRegistry(t)
		out := make(chan model.Event, 8)
		one, two := camera("a", model.ProtocolONVIF), camera("b", model.ProtocolXM)
		in := inputsFor(one, two, camera("gb", model.ProtocolGB28181), camera("rtsp", model.ProtocolRTSP))
		in["mismatch"] = Input{Device: &one.device, Adapter: two}
		syncJobs := func() {
			r.Sync(t.Context(), in, model.AlgorithmConfig{}, out)
			synctest.Wait()
		}
		syncJobs()
		syncJobs()
		if r.Scheduled() != 2 || len(one.subscriptions) != 1 || len(two.subscriptions) != 1 {
			t.Fatal("duplicate or missing device subscription")
		}
		one.events <- model.Event{DeviceID: "b", Type: model.EventMotion}
		one.events <- model.Event{Type: "unknown"}
		one.events <- model.Event{Type: model.EventHuman, Data: map[string]any{"uri": "opaque", "audio": []byte{1, 2}}}
		synctest.Wait()
		if len(out) != 1 {
			t.Fatal("accepted spoofed identity or unknown event")
		}
		if e := <-out; e.DeviceID != "a" || e.Type != model.EventHuman || e.Timestamp.IsZero() || len(e.Data) != 1 || e.Data["source"] != "onvif" {
			t.Fatal("untrusted metadata escaped normalization")
		}
		two.events <- model.Event{Type: model.EventMotion, Data: map[string]any{"channel": 3, "source": "untrusted", "frame": []byte{1}}}
		synctest.Wait()
		if len(out) != 1 {
			t.Fatal("missing XM event")
		}
		if e := <-out; e.DeviceID != "b" || len(e.Data) != 2 || e.Data["source"] != "xm" || e.Data["channel"] != 3 {
			t.Fatal("invalid XM event metadata")
		}
		replacement := camera("a", model.ProtocolONVIF)
		in = inputsFor(replacement, two)
		syncJobs()
		if one.subscriptions[0].Err() == nil || len(replacement.subscriptions) != 1 || two.subscriptions[0].Err() != nil {
			t.Fatal("replacement must affect only the changed device")
		}
		one.events <- model.Event{Type: model.EventMotion}
		replacement.events <- model.Event{Type: model.EventSound}
		synctest.Wait()
		if len(out) != 1 || (<-out).Type != model.EventSound {
			t.Fatal("retired source still emitting")
		}
		two.device.Enabled = false
		delete(in, "a")
		syncJobs()
		if r.Scheduled() != 0 || two.subscriptions[0].Err() == nil || replacement.subscriptions[0].Err() == nil {
			t.Fatal("disabled or deleted device still active")
		}
	})
}

func TestAutomaticRetryAndRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, admin := activeRegistry(t)
		s := camera("camera", model.ProtocolXM)
		out := make(chan model.Event)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		syncJobs := func() {
			r.Sync(ctx, inputsFor(s), model.AlgorithmConfig{}, out)
			synctest.Wait()
		}
		syncJobs()
		close(s.events)
		synctest.Wait()
		if s.subscriptions[0].Err() == nil {
			t.Fatal("previous attempt not released")
		}
		s.events = make(chan model.Event, 1)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if len(s.subscriptions) != 2 {
			t.Fatal("closed event source did not reconnect")
		}
		s.events <- model.Event{Type: model.EventHuman}
		synctest.Wait() // 接收端不读，转发必须还能停止。
		if err := r.safety.SetAutomation(admin, false); err != nil {
			t.Fatal(err)
		}
		syncJobs()
		if r.Scheduled() != 0 || s.subscriptions[1].Err() == nil {
			t.Fatal("automation off did not stop forwarding")
		}
		if err := r.safety.SetAutomation(admin, true); err != nil {
			t.Fatal(err)
		}
		syncJobs()
		cancel()
		synctest.Wait()
		if r.Scheduled() != 0 || len(s.subscriptions) != 3 || s.subscriptions[2].Err() == nil {
			t.Fatal("parent shutdown leaked task")
		}
		ctx = t.Context()
		syncJobs()
		out = make(chan model.Event, 1)
		syncJobs()
		if len(s.subscriptions) != 5 || s.subscriptions[3].Err() == nil {
			t.Fatal("replaced output was not reattached")
		}
		r.CloseAll()
		r.CloseAll()
		syncJobs()
		if len(s.subscriptions) != 6 || r.Scheduled() != 1 {
			t.Fatal("could not restart after stop")
		}
		r.safety.StopAll()
		syncJobs()
		if r.Scheduled() != 0 || s.subscriptions[5].Err() == nil {
			t.Fatal("safety stop ignored")
		}
	})
}

func TestAnalysisReconfiguration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, admin := activeRegistry(t)
		if err := r.SetEnabled(t.Context(), true); !errors.Is(err, model.ErrUnauthorized) {
			t.Fatal("enabled without administrator")
		}
		r.SetEnabledInternal(true)
		s := camera("test", model.ProtocolONVIF)
		s.device.Capabilities.Audio = false
		out := make(chan model.Event, 4)
		cfg := model.AlgorithmConfig{Enabled: true, Model: "local-sound"}
		syncJobs := func() {
			r.Sync(t.Context(), inputsFor(s), cfg, out)
			synctest.Wait()
		}
		syncJobs()
		if r.Scheduled() != 1 || len(s.registrations) != 0 {
			t.Fatal("sound analysis started on silent camera")
		}
		s.device.Capabilities.Audio = true
		syncJobs()
		syncJobs()
		if r.Scheduled() != 2 || len(s.registrations) != 1 {
			t.Fatal("analysis was duplicated")
		}
		cfg.Confidence = 0.9
		syncJobs()
		if s.exited != 1 || len(s.registrations) != 2 || len(s.subscriptions) != 1 {
			t.Fatal("threshold change restarted unrelated work")
		}
		original := s
		s = camera("test", model.ProtocolONVIF)
		syncJobs()
		if original.exited != 2 || original.subscriptions[0].Err() == nil || len(s.registrations) != 1 {
			t.Fatal("device replaced before old registration finished")
		}
		if err := r.SetEnabled(admin, false); err != nil {
			t.Fatal(err)
		}
		if s.exited != 1 || r.Scheduled() != 1 || s.subscriptions[0].Err() != nil {
			t.Fatal("local toggle should only stop local work")
		}
		if err := r.SetEnabled(admin, true); err != nil {
			t.Fatal(err)
		}
		cfg.Model = "unsupported"
		syncJobs()
		if r.Scheduled() != 1 {
			t.Fatal("unknown model scheduled")
		}
		cfg.Model = "local-motion"
		syncJobs()
		r.CloseAll()
		if s.exited != 2 || r.Scheduled() != 0 {
			t.Fatal("close returned with registration pending")
		}
	})
}

func TestRegisteredONVIFDetectorLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := activeRegistry(t)
		r.SetEnabledInternal(true)
		one, two := camera("one", model.ProtocolONVIF), camera("two", model.ProtocolONVIF)
		for _, s := range []*fakeSource{one, two} {
			if err := r.Register(NewONVIFEventDetector(s)); err != nil {
				t.Fatal(err)
			}
		}
		out := make(chan model.Event, 2)
		for range 2 {
			if err := r.StartAll(t.Context(), []*model.Device{&one.device, &two.device}, out); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		if len(one.subscriptions) != 1 || len(two.subscriptions) != 1 || r.Scheduled() != 2 {
			t.Fatal("per-device plugin filtering failed")
		}
		one.events <- model.Event{Type: model.EventMotion}
		synctest.Wait()
		if len(out) != 1 || (<-out).DeviceID != "one" {
			t.Fatal("plugin event not routed")
		}
		close(one.events)
		synctest.Wait()
		one.events = make(chan model.Event, 1)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if len(one.subscriptions) != 2 || len(two.subscriptions) != 1 {
			t.Fatal("plugin did not reconnect independently")
		}
		r.SetEnabledInternal(false)
		if one.subscriptions[1].Err() == nil || two.subscriptions[0].Err() == nil || r.Scheduled() != 0 {
			t.Fatal("plugin tasks leaked")
		}
	})
}

func TestConcurrentSyncClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := activeRegistry(t)
		s := camera("a", model.ProtocolONVIF)
		out := make(chan model.Event)
		cfg := model.AlgorithmConfig{Enabled: true, Model: "local-motion"}
		r.SetEnabledInternal(true)
		in := inputsFor(s)
		for i := range 30 {
			go r.Sync(t.Context(), in, cfg, out)
			if i%3 == 0 {
				go r.CloseAll()
			}
		}
		synctest.Wait()
		r.CloseAll()
		if r.Scheduled() != 0 || s.exited != len(s.registrations) {
			t.Fatal("concurrent close leaked stream registration")
		}
		for _, sub := range s.subscriptions {
			if sub.Err() == nil {
				t.Fatal("concurrent close leaked subscription")
			}
		}
	})
}
