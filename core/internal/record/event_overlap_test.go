package record

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/model"
)

func TestRepeatedTriggerExtendsTail(t *testing.T) {
	r, source, admin := testRecorder(t)
	if err := r.safety.SetAutomation(admin, true); err != nil {
		t.Fatal(err)
	}
	source.latency = time.Minute
	plan, _ := r.Plan("test")
	plan.EventWindowEnabled = true
	r.SetPlan(plan)
	origin := time.Now().Add(-150 * time.Second)
	trigger := func(at int) {
		r.triggerWindow(t.Context(), "test", origin.Add(time.Duration(at)*time.Second))
	}
	trigger(150)
	r.mu.Lock()
	b := r.buffers["test"]
	r.mu.Unlock()
	if b == nil || b.plan.EventPreSeconds != 150 || b.plan.EventPostSeconds != 150 {
		t.Fatal("default pre/post split changed")
	}

	var clips [][2]time.Duration
	archive := func(from, to time.Duration) error {
		clips = append(clips, [2]time.Duration{from, to})
		if len(clips) == 1 {
			trigger(501) // Received while the first clip is being written.
		}
		return nil
	}
	for _, step := range []struct{ at, through int }{{150, 200}, {250, 300}, {350, 400}, {330, 499}} {
		trigger(step.at)
		cutoff, err := r.advanceWindow(b, origin, 0, time.Duration(step.through)*time.Second, archive)
		if err != nil || len(clips) != 0 || cutoff > 0 {
			t.Fatal("archived early or discarded the initial pre-roll")
		}
	}
	if _, err := r.advanceWindow(b, origin, 0, 500*time.Second, archive); err != nil {
		t.Fatal(err)
	}
	if len(clips) != 1 || clips[0] != [2]time.Duration{0, 500 * time.Second} || !r.Status("test").EventPending {
		t.Fatalf("unexpected first window or lost concurrent event: %v", clips)
	}
	if _, err := r.advanceWindow(b, origin, 350*time.Second, 652*time.Second, archive); err != nil {
		t.Fatal(err)
	}
	if len(clips) != 2 || clips[1] != [2]time.Duration{500 * time.Second, 651 * time.Second} || r.Status("test").EventPending {
		t.Fatalf("continuation has a gap or duplicates archived media: %v", clips)
	}
	trigger(900)
	if _, err := r.advanceWindow(b, origin, 750*time.Second, 1050*time.Second, archive); err != nil {
		t.Fatal(err)
	}
	if len(clips) != 3 || clips[2] != [2]time.Duration{750 * time.Second, 1050 * time.Second} {
		t.Fatal("an independent event should get the default 300s")
	}
}

func TestSustainedEventWindow(t *testing.T) {
	r, _, _ := testRecorder(t)
	origin := time.Now()
	b := &eventBuffer{
		plan:    model.RecordingPlan{DeviceID: "test", EventPreSeconds: 60, EventPostSeconds: 240},
		start:   origin,
		trigger: origin.Add(2 * time.Hour),
	}
	var clips [][2]time.Duration
	archive := func(from, to time.Duration) error {
		clips = append(clips, [2]time.Duration{from, to})
		return nil
	}
	if _, err := r.advanceWindow(b, origin, 5*time.Second, 2*time.Hour, archive); err != nil {
		t.Fatal(err)
	}
	if !b.partial || b.trigger.IsZero() || len(clips) != 1 || clips[0] != [2]time.Duration{5 * time.Second, 2 * time.Hour} {
		t.Fatal("expected a bounded first clip with partial pre-roll")
	}
	if _, err := r.advanceWindow(b, origin, 2*time.Hour, 2*time.Hour+240*time.Second, archive); err != nil {
		t.Fatal(err)
	}
	if b.partial || !b.trigger.IsZero() || len(clips) != 2 || clips[1] != [2]time.Duration{2 * time.Hour, 2*time.Hour + 240*time.Second} {
		t.Fatal("custom tail lost after rolling over a sustained event")
	}
}

func TestPostOnlyTail(t *testing.T) {
	for _, kind := range []string{"motion", "manual", "schedule"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, _, admin := testRecorder(t)
				if err := r.safety.SetAutomation(admin, true); err != nil {
					t.Fatal(err)
				}
				plan, _ := r.Plan("test")
				plan.EventWindowEnabled = true
				plan.EventPostSeconds = 10
				r.SetPlan(plan)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				item := &recording{kind: kind, ready: true, cancel: stop, done: make(chan struct{})}
				r.active["test"] = item
				defer delete(r.active, "test")
				defer close(item.done)
				r.stopAfter(item, 10*time.Second)
				events := make(chan model.Event)
				defer close(events)
				go NewMotionRecordSupervisor(r, r.safety, r.config).Run(t.Context(), events)
				for _, typ := range []model.EventType{model.EventMotion, model.EventHuman} {
					time.Sleep(4 * time.Second)
					events <- model.Event{DeviceID: "test", Type: typ}
					synctest.Wait()
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if kind != "motion" {
					if ctx.Err() == nil {
						t.Fatal("event extended an unrelated recording")
					}
					return
				}
				if ctx.Err() != nil {
					t.Fatal("repeat did not extend the original 10s timer")
				}
				events <- model.Event{DeviceID: "test", Type: model.EventBabyCry}
				time.Sleep(8*time.Second - time.Millisecond)
				synctest.Wait()
				if ctx.Err() != nil {
					t.Fatal("stopped before latest trigger plus 10s")
				}
				time.Sleep(time.Millisecond)
				synctest.Wait()
				if ctx.Err() == nil {
					t.Fatal("reminder extended recording or deadline was missed")
				}
			})
		})
	}
}
