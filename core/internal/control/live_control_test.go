package control

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

type liveAdapter struct {
	*stubAdapter
	moves, stops, frames, ends atomic.Int32
	opening                    chan struct{}
	writeStarted               chan struct{}
	writeRelease               chan struct{}
}

func (a *liveAdapter) PTZ(_ context.Context, cmd model.PTZCommand) error {
	if cmd.Direction == model.PTZStop {
		a.stops.Add(1)
	} else {
		a.moves.Add(1)
	}
	return nil
}
func (a *liveAdapter) Talk(ctx context.Context, on bool) error {
	if !on {
		a.ends.Add(1)
		return nil
	}
	if a.opening != nil {
		close(a.opening)
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}
func (a *liveAdapter) WriteTalkAudio(ctx context.Context, _ []byte) error {
	a.frames.Add(1)
	if a.writeStarted != nil {
		close(a.writeStarted)
		select {
		case <-a.writeRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func liveControls(t *testing.T, timeout int) (context.Context, *liveAdapter, *TalkController, *PTZController) {
	t.Helper()
	ctx := WithAuthenticatedSession(t.Context(), "operator", model.RoleAdmin, "synthetic-A")
	a := &liveAdapter{stubAdapter: &stubAdapter{device: &model.Device{ID: "test", Enabled: true, Capabilities: model.Capabilities{Talk: true, PTZ: true}}}}
	m := map[string]protocol.Adapter{"test": a}
	gate := NewSafetyState()
	if gate.SetPTZ(ctx, true) != nil {
		t.Fatal("failed to enable test controls")
	}
	cfg := model.SafetyConfig{TalkMaxDurationMS: timeout, PTZCooldownMS: 1, PTZMaxDurationMS: 2000}
	lock := &ControlLock{}
	talk := NewTalkController(m, gate, cfg, lock)
	ptz := NewPTZController(m, gate, cfg, lock)
	t.Cleanup(talk.ForceStopAll)
	t.Cleanup(ptz.ForceStopAll)
	return ctx, a, talk, ptz
}

func TestTalkSessionIsolation(t *testing.T) {
	ctx, a, talk, ptz := liveControls(t, 2000)
	same := WithAuthenticatedSession(t.Context(), "operator", model.RoleAdmin, "synthetic-A")
	other := WithAuthenticatedSession(t.Context(), "operator", model.RoleAdmin, "synthetic-B")
	if err := talk.Start(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, 320)
	if !errors.Is(talk.WriteAudio(other, "test", frame), model.ErrUnauthorized) || a.frames.Load() != 0 {
		t.Fatal("different login sent audio")
	}
	if !errors.Is(talk.Stop(other, "test"), model.ErrConflict) {
		t.Fatal("different login ended the session")
	}
	if err := talk.WriteAudio(same, "test", frame); err != nil || a.frames.Load() != 1 {
		t.Fatal("same login could not upload")
	}
	for _, n := range []int{0, 1, 161, 1760} {
		if !errors.Is(talk.WriteAudio(ctx, "test", make([]byte, n)), model.ErrUnsupported) {
			t.Fatalf("accepted %d bytes", n)
		}
	}
	if err := ptz.Move(ctx, "test", model.PTZCommand{Direction: model.PTZUp}); !errors.Is(err, model.ErrConflict) {
		t.Fatal("PTZ during talk")
	}
	talk.CancelSession(SessionID("synthetic-B"))
	if !talk.Status("test").Active {
		t.Fatal("other logout interrupted talk")
	}
	talk.CancelSession(SessionID("synthetic-A"))
	if a.ends.Load() != 1 || talk.WriteAudio(ctx, "test", frame) == nil {
		t.Fatal("logout did not release audio")
	}
	if err := ptz.Move(ctx, "test", model.PTZCommand{Direction: model.PTZLeft}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(talk.Start(ctx, "test"), model.ErrConflict) {
		t.Fatal("talk during movement")
	}
	ptz.SetLookup(func(string) protocol.Adapter { return nil })
	ptz.CancelDevice("test")
	if a.stops.Load() != 1 {
		t.Fatal("missing stop on detached adapter")
	}
	if err := talk.Start(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	talk.ForceStopAll()
	if a.ends.Load() != 2 {
		t.Fatal("safety stop missed talk")
	}
}

func TestTalkPendingAndTimeout(t *testing.T) {
	ctx, a, talk, ptz := liveControls(t, 120)
	a.opening = make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- talk.Start(ctx, "test") }()
	select {
	case <-a.opening:
	case <-time.After(time.Second):
		t.Fatal("did not start opening")
	}
	if err := talk.Stop(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("late start survived release")
		}
	case <-time.After(time.Second):
		t.Fatal("pending talk leaked")
	}
	a.opening = nil
	if err := talk.Start(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	// The adapter increments ends before the timeout handler has finished
	// recording the stop and releasing the shared PTZ/talk control lock.
	for !talk.control.TryAcquire() {
		if time.Now().After(deadline) {
			t.Fatal("session timeout did not release control")
		}
		time.Sleep(5 * time.Millisecond)
	}
	talk.control.Release()
	if talk.Status("test").Active || a.ends.Load() != 2 {
		t.Fatal("session timeout did not close audio")
	}
	if err := ptz.Move(ctx, "test", model.PTZCommand{Direction: model.PTZRight, DurationMS: 30}); err != nil {
		t.Fatal(err)
	}
	for a.stops.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if a.stops.Load() != 1 {
		t.Fatal("missing movement timeout")
	}
}

func TestForceStopInterruptsDrainingFrame(t *testing.T) {
	ctx, a, talk, _ := liveControls(t, 3000)
	a.writeStarted, a.writeRelease = make(chan struct{}), make(chan struct{})
	defer close(a.writeRelease)
	if err := talk.Start(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { written <- talk.WriteAudio(ctx, "test", make([]byte, 160)) }()
	<-a.writeStarted
	stopped := make(chan error, 1)
	go func() { stopped <- talk.Stop(ctx, "test") }()
	for deadline := time.Now().Add(time.Second); talk.Status("test").Active && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if talk.Status("test").Active || len(stopped) != 0 {
		t.Fatal("normal stop did not drain the frame")
	}
	talk.safety.StopAll()
	talk.ForceStopAll()
	if a.ends.Load() != 1 || !talk.control.TryAcquire() {
		t.Fatal("safety stop missed the draining session")
	}
	talk.control.Release()
	if !errors.Is(<-written, context.Canceled) || <-stopped != nil {
		t.Fatal("draining write was not interrupted cleanly")
	}
}

type blockedCloseAdapter struct {
	*liveAdapter
	release <-chan struct{}
}

func (a *blockedCloseAdapter) Talk(ctx context.Context, on bool) error {
	if !on {
		<-a.release
	}
	return a.liveAdapter.Talk(ctx, on)
}

func TestForceStopRevokesWholeBroadcastBeforeClosing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, _, talk, _ := liveControls(t, 3000)
		release := make(chan struct{})
		sources := make(map[string]protocol.Adapter)
		talk.SetLookup(func(id string) protocol.Adapter { return sources[id] })
		for _, id := range []string{"first", "second"} {
			a := &liveAdapter{stubAdapter: &stubAdapter{device: &model.Device{ID: id, Enabled: true, Capabilities: model.Capabilities{Talk: true}}}}
			sources[id] = &blockedCloseAdapter{liveAdapter: a, release: release}
			if err := talk.StartBroadcast(ctx, id); err != nil {
				close(release)
				t.Fatal(err)
			}
		}
		done := make(chan struct{})
		go func() { talk.ForceStopAll(); close(done) }()
		synctest.Wait()
		for id := range sources {
			if err := talk.WriteAudio(ctx, id, make([]byte, 160)); !errors.Is(err, model.ErrDisabled) {
				t.Error("late frame accepted during forced shutdown")
			}
		}
		close(release)
		<-done
	})
}

func TestTalkStopWaitsForInFlightAudioWithoutHoldingControllerMutex(t *testing.T) {
	ctx, a, talk, _ := liveControls(t, 3000)
	a.writeStarted = make(chan struct{})
	a.writeRelease = make(chan struct{})
	if err := talk.Start(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { written <- talk.WriteAudio(ctx, "test", make([]byte, 320)) }()
	select {
	case <-a.writeStarted:
	case <-time.After(time.Second):
		t.Fatal("audio write did not start")
	}
	stopped := make(chan error, 1)
	go func() { stopped <- talk.Stop(ctx, "test") }()
	select {
	case <-stopped:
		t.Fatal("stop raced an in-flight device write")
	case <-time.After(20 * time.Millisecond):
	}
	close(a.writeRelease)
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if a.ends.Load() != 1 || talk.Status("test").Active {
		t.Fatal("device audio session was not closed")
	}
	if err := talk.WriteAudio(ctx, "test", make([]byte, 320)); !errors.Is(err, model.ErrDisabled) {
		t.Fatalf("late audio accepted: %v", err)
	}
}

func TestBroadcastTalkUsesIdleWatchdogInsteadOfUserTalkLimit(t *testing.T) {
	ctx, a, talk, _ := liveControls(t, 100)
	if err := talk.StartBroadcast(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(130 * time.Millisecond)
	if !talk.Status("test").Active {
		t.Fatal("broadcast ended at the push-to-talk duration limit")
	}
	if err := talk.WriteAudio(ctx, "test", make([]byte, 320)); err != nil {
		t.Fatal(err)
	}
	if a.frames.Load() != 1 {
		t.Fatal("broadcast frame not written")
	}
	if err := talk.Stop(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if talk.Status("test").Active || a.ends.Load() != 1 {
		t.Fatal("broadcast did not release device")
	}
}

func TestBroadcastGroupIsolation(t *testing.T) {
	ctx, a, talk, _ := liveControls(t, 0)
	b := &liveAdapter{stubAdapter: &stubAdapter{device: &model.Device{ID: "b", Enabled: true, Capabilities: model.Capabilities{Talk: true}}}}
	talk.SetLookup(func(id string) protocol.Adapter {
		if id == "test" {
			return a
		}
		return b
	})
	other := WithAuthenticatedSession(t.Context(), "operator", model.RoleAdmin, "other")
	if talk.StartBroadcast(ctx, "test") != nil || talk.StartBroadcast(other, "b") != model.ErrConflict || talk.StartBroadcast(ctx, "test") != model.ErrConflict || talk.StartBroadcast(ctx, "b") != nil {
		t.Fatal("unexpected group membership")
	}
	if talk.Stop(ctx, "test") != nil || talk.Start(ctx, "test") != model.ErrConflict || !talk.Status("b").Active {
		t.Fatal("released group too early")
	}
	if talk.StartBroadcast(ctx, "test") != nil {
		t.Fatal("cannot rejoin")
	}
	talk.CancelSession(SessionID("synthetic-A"))
	if a.ends.Load() != 2 || b.ends.Load() != 1 || talk.Start(other, "test") != nil {
		t.Fatal("logout leaked a group member or lock")
	}
}
