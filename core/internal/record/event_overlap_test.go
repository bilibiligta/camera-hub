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

func TestArchiveStopGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		capture, stop := context.WithCancel(t.Context())
		job, cancel := archiveContext(capture)
		defer cancel()
		time.Sleep(time.Second)
		stop()
		synctest.Wait()
		time.Sleep(3*time.Second - time.Millisecond)
		if job.Err() != nil {
			t.Fatal("sealed local media did not receive a close grace period")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if job.Err() == nil {
			t.Fatal("remux remained active after close grace period")
		}
	})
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
	oldest := 5 * time.Second
	for _, end := range []time.Duration{1805, 3605, 5405, 7205, 7440} {
		end *= time.Second
		if _, err := r.advanceWindow(b, origin, oldest, end, archive); err != nil {
			t.Fatal(err)
		}
		if len(clips) == 0 || clips[len(clips)-1] != [2]time.Duration{oldest, end} || end-oldest > 30*time.Minute {
			t.Fatalf("gap, duplicate or oversized clip: %v", clips)
		}
		if b.partial != (len(clips) == 1) {
			t.Fatal("incorrect pre-roll status")
		}
		oldest = end
	}
	if !b.trigger.IsZero() || len(clips) != 5 {
		t.Fatal("custom tail lost after rolling over a sustained event")
	}
}

func TestLongEventKeyframeBoundary(t *testing.T) {
	r, _, _ := testRecorder(t)
	origin := time.Now()
	b := &eventBuffer{plan: model.RecordingPlan{DeviceID: "test", EventPreSeconds: 150, EventPostSeconds: 150}, start: origin, trigger: origin.Add(1700 * time.Second)}
	var clips [][2]time.Duration
	archive := func(a, z time.Duration) error { clips = append(clips, [2]time.Duration{a, z}); return nil }
	boundary := 1799 * time.Second
	if _, err := r.advanceWindow(b, origin, 0, 1801*time.Second, archive, cachePart{to: boundary}, cachePart{from: boundary, to: 1801 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.advanceWindow(b, origin, boundary, 1850*time.Second, archive); err != nil {
		t.Fatal(err)
	}
	if len(clips) != 2 || clips[0] != [2]time.Duration{0, boundary} || clips[1] != [2]time.Duration{boundary, 1850 * time.Second} {
		t.Fatalf("wrong split: %v", clips)
	}
}

func TestLongEventFinalPartContainsTail(t *testing.T) {
	r, _, _ := testRecorder(t)
	origin := time.Now()
	b := &eventBuffer{
		plan:  model.RecordingPlan{DeviceID: "test", EventPreSeconds: 150, EventPostSeconds: 150},
		start: origin, trigger: origin.Add(1651 * time.Second),
	}
	var clips [][2]time.Duration
	archive := func(a, z time.Duration) error {
		clips = append(clips, [2]time.Duration{a, z})
		return nil
	}
	// The stream ends after a GOP spanning the 30-minute limit and the event end.
	cut := 1799 * time.Second
	last := 1802 * time.Second
	_, err := r.advanceWindow(b, origin, 0, last, archive, cachePart{to: cut}, cachePart{from: cut, to: last})
	if err != nil || !b.trigger.IsZero() || len(clips) != 2 || clips[0] != [2]time.Duration{0, cut} || clips[1] != [2]time.Duration{cut, 1801 * time.Second} {
		t.Fatalf("tail left pending until another GOP: %v, %v", clips, err)
	}
}

func TestPostOnlySchedulePriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _, admin := testRecorder(t)
		if err := r.safety.SetAutomation(admin, true); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		item := &recording{kind: "motion", ready: true, cancel: stop, done: make(chan struct{})}
		r.active["test"] = item
		defer delete(r.active, "test")
		defer close(item.done)
		r.stopAfter(item, time.Second)
		now := time.Now()
		r.schedules["test"] = Schedule{Enabled: true, Days: Weekdays{int(now.Weekday())}, Start: now.Format("15:04"), End: now.Add(time.Minute).Format("15:04")}
		r.reconcile(t.Context(), now)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if ctx.Err() != nil || item.kind != "schedule" || r.allowedLocked("test", "motion", now) || !r.allowedLocked("test", "motion", now.Add(time.Minute)) {
			t.Fatal("schedule did not take priority in its window")
		}
		r.schedules["test"] = Schedule{Enabled: true, Continuous: true}
		r.pausedUntil["test"] = now.Add(time.Hour)
		if r.allowedLocked("test", "motion", now) {
			t.Fatal("event bypassed a paused continuous plan")
		}
	})
}

func TestPostOnlyStopAcrossScheduleHandoff(t *testing.T) {
	for _, mode := range []string{"before", "after", "continuous"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, _, admin := testRecorder(t)
				if err := r.safety.SetAutomation(admin, true); err != nil {
					t.Fatal(err)
				}
				now := time.Now()
				s := Schedule{Enabled: true, Days: Weekdays{int(now.Weekday())}, Start: now.Format("15:04"), End: now.Add(time.Minute).Format("15:04")}
				if mode == "continuous" {
					s = Schedule{Enabled: true, Continuous: true}
				}
				r.schedules["test"] = s
				ctx, cancel := context.WithCancel(t.Context())
				item := &recording{kind: "motion", ready: true, cancel: cancel, done: make(chan struct{})}
				r.active["test"] = item
				defer r.finish("test", item, nil)
				r.stopAfter(item, time.Hour)
				if mode == "after" {
					r.reconcile(t.Context(), now)
				}
				result := make(chan error, 1)
				request, stop := context.WithTimeout(admin, time.Second)
				defer stop()
				go func() { result <- r.Stop(request, "test") }()
				synctest.Wait()
				if ctx.Err() == nil || r.allowedLocked("test", "schedule", now) || r.allowedLocked("test", "motion", now) {
					t.Error("stop did not pause the current recording window")
				}
				r.reconcile(t.Context(), now)
				if mode != "after" && item.takenOver {
					t.Error("a cancelled event was promoted to scheduled recording")
				}
				r.stopAfter(item, time.Hour) // late first-frame callback
				if !item.deadline.IsZero() {
					t.Error("late first frame restored a cancelled deadline")
				}
				time.Sleep(time.Second)
				synctest.Wait()
				select {
				case err := <-result:
					if err != context.DeadlineExceeded {
						t.Errorf("wrong request result while sealing: %v", err)
					}
				default:
					t.Error("stop kept waiting for a slow remux after request expiry")
				}
				nextKind := "motion"
				if s.Continuous {
					nextKind = "schedule"
				}
				if r.active["test"] != item || !r.allowedLocked("test", nextKind, s.endOfWindow(now)) {
					t.Error("lost ownership during sealing or failed to resume after pause")
				}
			})
		})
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

func TestFirstEventAfterScheduleWaitsForSeal(t *testing.T) {
	for _, mode := range []string{"pre", "post", "stopped", "expiredMotion"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, source, admin := testRecorder(t)
				source.latency = time.Minute
				if err := r.safety.SetAutomation(admin, true); err != nil {
					t.Fatal(err)
				}
				plan, _ := r.Plan("test")
				plan.EventWindowEnabled = true
				if mode == "post" || mode == "expiredMotion" {
					plan.EventPostSeconds = 30
				}
				r.SetPlan(plan)
				// An expired recording still owns the device while FFmpeg seals the last segment.
				done, stop := context.WithCancel(t.Context())
				item := &recording{kind: "schedule", ready: true, done: make(chan struct{}), cancel: stop}
				r.active["test"] = item
				if mode == "expiredMotion" {
					item.kind = "motion"
					r.stopAfter(item, time.Second)
					time.Sleep(time.Second)
					synctest.Wait()
				}
				events := make(chan model.Event)
				defer close(events)
				go NewMotionRecordSupervisor(r, r.safety, r.config).Run(t.Context(), events)
				for range 2 {
					events <- model.Event{DeviceID: "test", Type: model.EventMotion}
				}
				synctest.Wait()
				if done.Err() == nil {
					t.Error("expired schedule has not been asked to stop")
				}
				if mode == "stopped" {
					r.safety.StopAll()
				}
				r.finish("test", item, nil)
				synctest.Wait()
				got := r.Status("test")
				if got.EventPending != (mode == "pre") || got.Starting != (mode == "post" || mode == "expiredMotion") || got.Kind == "schedule" {
					t.Fatalf("unexpected handoff after sealing: %+v", got)
				}
			})
		})
	}
}
