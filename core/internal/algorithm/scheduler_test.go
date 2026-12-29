package algorithm

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
)

type fakeSource struct {
	mu            sync.Mutex
	exited        atomic.Int64
	device        model.Device
	events        chan model.Event
	subscriptions []context.Context
	registrations []context.Context
}

func camera(id string, p model.Protocol) *fakeSource {
	return &fakeSource{
		device: model.Device{ID: id, Protocol: p, Enabled: true, Capabilities: model.Capabilities{Events: true, Audio: true}},
		events: make(chan model.Event, 8),
	}
}

func (s *fakeSource) Device() *model.Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.device
	return &d
}
func (s *fakeSource) setAudio(enabled bool) {
	s.mu.Lock()
	s.device.Capabilities.Audio = enabled
	s.mu.Unlock()
}
func (s *fakeSource) setEnabled(enabled bool) { s.mu.Lock(); s.device.Enabled = enabled; s.mu.Unlock() }
func (s *fakeSource) Events(ctx context.Context) (<-chan model.Event, error) {
	s.mu.Lock()
	s.subscriptions = append(s.subscriptions, ctx)
	events := s.events
	s.mu.Unlock()
	return events, nil
}

func (s *fakeSource) sendEvent(event model.Event) {
	s.mu.Lock()
	ch := s.events
	s.mu.Unlock()
	ch <- event
}
func (s *fakeSource) closeEvents() { s.mu.Lock(); ch := s.events; s.mu.Unlock(); close(ch) }
func (s *fakeSource) replaceEvents() {
	s.mu.Lock()
	s.events = make(chan model.Event, 1)
	s.mu.Unlock()
}

func (s *fakeSource) RelayURL(id string) (string, error) {
	return "rtsp://127.0.0.1:8554/" + id, nil
}

func (s *fakeSource) StreamURL(ctx context.Context) (string, error) {
	s.mu.Lock()
	s.registrations = append(s.registrations, ctx)
	s.mu.Unlock()
	<-ctx.Done()
	s.exited.Add(1)
	return "", ctx.Err()
}

func (s *fakeSource) subscriptionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.subscriptions)
}
func (s *fakeSource) subscription(index int) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.subscriptions[index]
}
func (s *fakeSource) subscriptionSnapshot() []context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]context.Context(nil), s.subscriptions...)
}
func (s *fakeSource) registrationCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.registrations)
}
func (s *fakeSource) registration(index int) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registrations[index]
}
func (s *fakeSource) exitCount() int { return int(s.exited.Load()) }

func inputsFor(sources ...*fakeSource) map[string]Input {
	in := make(map[string]Input)
	for _, s := range sources {
		d := s.Device()
		in[d.ID] = Input{Device: d, Adapter: s, Relay: s}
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
		if r.Scheduled() != 2 || one.subscriptionCount() != 1 || two.subscriptionCount() != 1 {
			t.Fatal("duplicate or missing device subscription")
		}
		one.sendEvent(model.Event{DeviceID: "b", Type: model.EventMotion})
		one.sendEvent(model.Event{Type: "unknown"})
		one.sendEvent(model.Event{Type: model.EventHuman, Data: map[string]any{"uri": "opaque", "audio": []byte{1, 2}}})
		synctest.Wait()
		if len(out) != 1 {
			t.Fatal("accepted spoofed identity or unknown event")
		}
		if e := <-out; e.DeviceID != "a" || e.Type != model.EventHuman || e.Timestamp.IsZero() || len(e.Data) != 1 || e.Data["source"] != "onvif" {
			t.Fatal("untrusted metadata escaped normalization")
		}
		two.sendEvent(model.Event{Type: model.EventMotion, Data: map[string]any{"channel": 3, "source": "untrusted", "frame": []byte{1}}})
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
		if one.subscription(0).Err() == nil || replacement.subscriptionCount() != 1 || two.subscription(0).Err() != nil {
			t.Fatal("replacement must affect only the changed device")
		}
		one.sendEvent(model.Event{Type: model.EventMotion})
		replacement.sendEvent(model.Event{Type: model.EventSound})
		synctest.Wait()
		if len(out) != 1 || (<-out).Type != model.EventSound {
			t.Fatal("retired source still emitting")
		}
		two.setEnabled(false)
		in["b"] = Input{Device: two.Device(), Adapter: two, Relay: two}
		delete(in, "a")
		syncJobs()
		if r.Scheduled() != 0 || two.subscription(0).Err() == nil || replacement.subscription(0).Err() == nil {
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
		s.closeEvents()
		synctest.Wait()
		if s.subscription(0).Err() == nil {
			t.Fatal("previous attempt not released")
		}
		s.replaceEvents()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if s.subscriptionCount() != 2 {
			t.Fatal("closed event source did not reconnect")
		}
		s.sendEvent(model.Event{Type: model.EventHuman})
		synctest.Wait() // 接收端不读，转发必须还能停止。
		if err := r.safety.SetAutomation(admin, false); err != model.ErrUnsupported {
			t.Fatal("legacy automation switch unexpectedly accepted")
		}
		syncJobs()
		if r.Scheduled() != 1 || s.subscription(1).Err() != nil {
			t.Fatal("legacy switch interrupted native event reception")
		}
		if e := <-out; e.Type != model.EventHuman {
			t.Fatal("native event lost after legacy request")
		}
		if err := r.safety.SetAutomation(admin, true); err != nil {
			t.Fatal(err)
		}
		syncJobs()
		cancel()
		synctest.Wait()
		if r.Scheduled() != 0 || s.subscriptionCount() != 2 || s.subscription(1).Err() == nil {
			t.Fatal("parent shutdown leaked task")
		}
		ctx = t.Context()
		syncJobs()
		out = make(chan model.Event, 1)
		syncJobs()
		if s.subscriptionCount() != 4 || s.subscription(2).Err() == nil {
			t.Fatal("replaced output was not reattached")
		}
		r.CloseAll()
		r.CloseAll()
		syncJobs()
		if s.subscriptionCount() != 5 || r.Scheduled() != 1 {
			t.Fatal("could not restart after stop")
		}
		r.safety.StopAll()
		syncJobs()
		if r.Scheduled() != 0 || s.subscription(4).Err() == nil {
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
		s.setAudio(false)
		out := make(chan model.Event, 4)
		cfg := model.AlgorithmConfig{Enabled: true, Model: "local-sound"}
		syncJobs := func() {
			r.Sync(t.Context(), inputsFor(s), cfg, out)
			synctest.Wait()
		}
		syncJobs()
		if r.Scheduled() != 1 || s.registrationCount() != 0 {
			t.Fatal("sound analysis started on silent camera")
		}
		s.setAudio(true)
		syncJobs()
		syncJobs()
		if r.Scheduled() != 2 || s.registrationCount() != 1 {
			t.Fatal("analysis was duplicated")
		}
		cfg.Confidence = 0.9
		syncJobs()
		if s.exitCount() != 1 || s.registrationCount() != 2 || s.subscriptionCount() != 1 {
			t.Fatal("threshold change restarted unrelated work")
		}
		original := s
		s = camera("test", model.ProtocolONVIF)
		syncJobs()
		if original.exitCount() != 2 || original.subscription(0).Err() == nil || s.registrationCount() != 1 {
			t.Fatal("device replaced before old registration finished")
		}
		if err := r.SetEnabled(admin, false); err != nil {
			t.Fatal(err)
		}
		if s.exitCount() != 1 || r.Scheduled() != 1 || s.subscription(0).Err() != nil {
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
		if s.exitCount() != 2 || r.Scheduled() != 0 {
			t.Fatal("close returned with registration pending")
		}
	})
}

func TestParallelLocalAnalysisModels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := activeRegistry(t)
		r.SetEnabledInternal(true)
		s := camera("parallel", model.ProtocolONVIF)
		out := make(chan model.Event, 4)
		r.Sync(t.Context(), inputsFor(s), model.AlgorithmConfig{
			Enabled: true, Model: "local-motion, local-sound, local-motion",
		}, out)
		synctest.Wait()
		if r.Scheduled() != 3 || s.registrationCount() != 2 {
			t.Fatalf("parallel models were not scheduled independently: jobs=%d registrations=%d", r.Scheduled(), s.registrationCount())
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
		if one.subscriptionCount() != 1 || two.subscriptionCount() != 1 || r.Scheduled() != 2 {
			t.Fatal("per-device plugin filtering failed")
		}
		one.sendEvent(model.Event{Type: model.EventMotion})
		synctest.Wait()
		if len(out) != 1 || (<-out).DeviceID != "one" {
			t.Fatal("plugin event not routed")
		}
		one.closeEvents()
		synctest.Wait()
		one.replaceEvents()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if one.subscriptionCount() != 2 || two.subscriptionCount() != 1 {
			t.Fatal("plugin did not reconnect independently")
		}
		r.SetEnabledInternal(false)
		if one.subscription(1).Err() == nil || two.subscription(0).Err() == nil || r.Scheduled() != 0 {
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
		if r.Scheduled() != 0 || s.exitCount() != s.registrationCount() {
			t.Fatal("concurrent close leaked stream registration")
		}
		for _, sub := range s.subscriptionSnapshot() {
			if sub.Err() == nil {
				t.Fatal("concurrent close leaked subscription")
			}
		}
	})
}
