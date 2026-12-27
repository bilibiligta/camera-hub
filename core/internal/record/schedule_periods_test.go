package record

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/model"
)

const weeklyFixture = `{"enabled":true,"periods":[
	{"days":[1,3],"start":"08:15","end":"09:00"},
	{"days":[1],"start":"18:00","end":"19:00"},
	{"days":[6,0],"start":"23:00","end":"01:00"},
	{"days":[0],"start":"00:30","end":"02:00"},
	{"days":[0],"start":"01:45","end":"03:00"}
]}`

func weeklySchedule(t *testing.T) Schedule {
	t.Helper()
	var s Schedule
	if err := json.Unmarshal([]byte(weeklyFixture), &s); err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestActiveScheduleAppliesMediaChanges(t *testing.T) {
	for _, change := range []string{"audio", "profile", "segment", "retention", "manual"} {
		t.Run(change, func(t *testing.T) {
			r, _, admin := testRecorder(t)
			r.config.Audio = true
			if err := r.safety.SetAutomation(admin, true); err != nil {
				t.Fatal(err)
			}
			p, _ := r.Plan("test")
			if err := r.SavePlan(p, &Schedule{Enabled: true, Continuous: true}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			item := &recording{cancel: cancel, done: make(chan struct{}), kind: "schedule"}
			switch change {
			case "audio":
				p.Audio = true
			case "profile":
				p.Profile = "sub"
			case "segment":
				p.SegmentMinutes = 2
			case "retention":
				p.RetentionDays++
			case "manual":
				item.kind = "manual"
				p.Audio = true
			}
			r.active["test"] = item
			go func() { <-ctx.Done(); r.finish("test", item, nil) }()
			if err := r.SavePlan(p, nil); err != nil {
				t.Fatal(err)
			}
			if changed := ctx.Err() != nil; changed != (change != "retention" && change != "manual") {
				t.Fatal("wrong recording lifecycle after policy update")
			}
		})
	}
}

func TestScheduleRunsImmediatelyOnBoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, adapter, admin := testRecorder(t)
		adapter.latency = time.Minute
		if err := r.safety.SetAutomation(admin, true); err != nil {
			t.Fatal(err)
		}
		p, _ := r.Plan("test")
		if err := r.SavePlan(p, &Schedule{Enabled: true, Continuous: true}); err != nil {
			t.Fatal(err)
		}
		<-r.planChanged // Simulate a restored plan without any recent edit.
		go r.runSchedules(t.Context())
		synctest.Wait()
		if !r.Status("test").Starting {
			t.Fatal("missed active window at boot")
		}
	})
}

func TestScheduleStartsOnServerMinuteAndRefreshesAudio(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, adapter, admin := testRecorder(t)
		r.config.Audio = true
		adapter.latency = time.Minute
		if err := r.safety.SetAutomation(admin, true); err != nil {
			t.Fatal(err)
		}
		start := time.Now().Truncate(time.Minute).Add(time.Minute)
		s := Schedule{Enabled: true, Days: Weekdays{int(start.Weekday())},
			Start: start.Format("15:04"), End: start.Add(time.Minute).Format("15:04")}
		p, _ := r.Plan("test")
		if err := r.SavePlan(p, &s); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Until(start) - 1300*time.Millisecond)
		go r.runSchedules(t.Context())
		synctest.Wait()
		if r.Status("test").Starting {
			t.Fatal("started before the selected minute")
		}
		time.Sleep(time.Until(start))
		synctest.Wait()
		r.mu.Lock()
		old := r.active["test"]
		r.mu.Unlock()
		if old == nil {
			t.Fatal("missed local clock boundary")
		}
		p.Audio = true
		if err := r.SavePlan(p, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		r.mu.Lock()
		next := r.active["test"]
		r.mu.Unlock()
		if next == nil || next == old || !time.Now().Equal(start) {
			t.Fatal("audio edit did not immediately reopen the scheduled source")
		}
	})
}

func TestScheduleMatchesServerZoneAcrossWeekBoundary(t *testing.T) {
	zone := time.FixedZone("UTC+8", 8*3600)
	s := Schedule{Enabled: true, Days: Weekdays{1}, Start: "00:00", End: "00:30"}
	sunday := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	if s.active(sunday) || !s.active(sunday.In(zone)) || s.active(sunday.Add(30*time.Minute).In(zone)) {
		t.Fatal("schedule used UTC instead of server-local day or end boundary")
	}
}

func TestWeeklySchedule(t *testing.T) {
	s := weeklySchedule(t)
	zone := time.FixedZone("server", 8*3600)
	at := func(day, hour, minute int) time.Time {
		return time.Date(2026, time.December, 19+day, hour, minute, 0, 0, zone) // 19 日是周六
	}
	for _, tc := range []struct {
		now, end time.Time
	}{
		{at(0, 22, 59), at(0, 22, 59)},
		{at(0, 23, 0), at(1, 3, 0)}, // 停止后跨周重叠时段不能提前重启
		{at(1, 0, 59), at(1, 3, 0)},
		{at(1, 3, 0), at(1, 3, 0)},
		{at(2, 0, 30), at(2, 1, 0)},
		{at(2, 8, 15), at(2, 9, 0)},
		{at(2, 9, 0), at(2, 9, 0)},
		{at(2, 18, 50), at(2, 19, 0)},
		{at(3, 0, 30), at(3, 0, 30)},
		{at(4, 8, 59), at(4, 9, 0)},
		{at(4, 18, 30), at(4, 18, 30)},
	} {
		if s.active(tc.now) != tc.end.After(tc.now) || !s.endOfWindow(tc.now).Equal(tc.end) {
			t.Errorf("at %v: active %t, end %v, want %v", tc.now, s.active(tc.now), s.endOfWindow(tc.now), tc.end)
		}
	}
	s.Enabled = false
	if s.active(at(2, 8, 30)) {
		t.Fatal("disabled schedule is active")
	}
	s.Enabled, s.Continuous = true, true
	if !s.active(at(4, 16, 30)) || !s.endOfWindow(at(4, 16, 30)).Equal(at(5, 0, 0)) {
		t.Fatal("continuous recording must ignore saved periods")
	}
}

func TestWeeklyPersistence(t *testing.T) {
	r, _, _ := testRecorder(t)
	file := filepath.Join(t.TempDir(), "settings.json")
	const legacy = `[{"device_id":"test","enabled":true,"schedule":{"enabled":true,"days":[2],"start":"22:00","end":"05:00"}}]`
	if err := os.WriteFile(file+".recording.json", []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.LoadPlans(file); err != nil {
		t.Fatal(err)
	}
	previous := r.Schedule("test")
	if !previous.active(time.Date(2026, 12, 23, 4, 59, 0, 0, time.UTC)) {
		t.Fatal("legacy schedule lost")
	}
	p := model.RecordingPlan{DeviceID: "second", Enabled: true, SegmentMinutes: 60}
	r.SetPlan(p)
	s := weeklySchedule(t)
	if err := r.SavePlan(p, &s); err != nil {
		t.Fatal(err)
	}
	s.Periods[0].Days[0] = 4
	s.Periods[1].Start = "10:00"
	snapshot := r.Schedule("second")
	snapshot.Periods[0].Days[1] = 6
	snapshot.Periods[1].End = "13:00"
	s = weeklySchedule(t)
	if !reflect.DeepEqual(r.Schedule("second"), s) {
		t.Fatal("saved schedule shares mutable storage")
	}
	restored, _, _ := testRecorder(t)
	restored.SetPlan(model.RecordingPlan{DeviceID: "second"})
	if err := restored.LoadPlans(file); err != nil {
		t.Fatal(err)
	}
	if plan, _ := restored.Plan("second"); plan != p || !reflect.DeepEqual(restored.Schedule("second"), s) ||
		!reflect.DeepEqual(restored.Schedule("test"), previous) {
		t.Fatal("device plans or schedules changed across restart")
	}
}

func TestWeeklyValidation(t *testing.T) {
	r, _, _ := testRecorder(t)
	p, _ := r.Plan("test")
	first := `{"days":[1],"start":"09:00","end":"10:00"}`
	for _, bad := range []string{
		`{"days":[],"start":"10:00","end":"12:00"}`,
		`{"days":[-1],"start":"10:00","end":"12:00"}`,
		`{"days":[7],"start":"10:00","end":"12:00"}`,
		`{"days":[1,1],"start":"10:00","end":"12:00"}`,
		`{"days":[1],"start":"9:00","end":"12:00"}`,
		`{"days":[1],"start":"09:00","end":"24:00"}`,
		`{"days":[1],"start":"09:00"}`,
	} {
		var s Schedule
		if err := json.Unmarshal([]byte(`{"enabled":true,"periods":[`+first+","+bad+`]}`), &s); err != nil {
			t.Fatal(err)
		}
		if err := r.SavePlan(p, &s); !errors.Is(err, model.ErrUnsupported) || !strings.Contains(err.Error(), "第 2") {
			t.Errorf("expected indexed validation error, got %v", err)
		}
	}
	if r.Schedule("test").Enabled {
		t.Fatal("invalid schedule committed")
	}
}

func TestWeeklyAllDayAndPause(t *testing.T) {
	r, _, admin := testRecorder(t)
	if err := r.safety.SetAutomation(admin, true); err != nil {
		t.Fatal(err)
	}
	p, _ := r.Plan("test")
	s := Schedule{Enabled: true, Periods: []SchedulePeriod{
		{Days: []int{1}, Start: "10:00", End: "10:00"},
		{Days: []int{2}, Start: "10:00", End: "11:00"},
		{Days: []int{2}, Start: "11:01", End: "14:00"},
	}}
	if err := r.SavePlan(p, &s); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	end := start.Add(25 * time.Hour)
	if s.active(start.Add(-time.Second)) || !s.active(start) || !s.active(end.Add(-time.Hour-time.Second)) ||
		s.active(end) || !s.endOfWindow(start).Equal(end) {
		t.Fatal("24 hour or adjacent window interpreted incorrectly")
	}
	r.pausedUntil["test"] = s.endOfWindow(start)
	if r.allowedLocked("test", "schedule", end.Add(-time.Minute)) || !r.allowedLocked("test", "manual", start) ||
		!r.allowedLocked("test", "schedule", end.Add(time.Minute)) {
		t.Fatal("manual pause did not expire between windows")
	}
	s.Periods[0].Days = []int{0, 1, 2, 3, 4, 5, 6}
	if !s.endOfWindow(start).Equal(start.Add(14 * time.Hour)) {
		t.Fatal("full weekly coverage must release at midnight")
	}
}

func TestWeeklySaveFailureRestoresPlan(t *testing.T) {
	r, _, _ := testRecorder(t)
	old, _ := r.Plan("test")
	s := weeklySchedule(t)
	if err := r.SavePlan(old, &s); err != nil {
		t.Fatal(err)
	}
	r.plansFile = t.TempDir() // a directory cannot be replaced by a settings file
	update := old
	update.SegmentMinutes = 1
	if err := r.SavePlan(update, &Schedule{}); err == nil {
		t.Fatal("persistence error not reported")
	}
	if p, _ := r.Plan("test"); p != old || !reflect.DeepEqual(r.Schedule("test"), s) {
		t.Fatal("failed save replaced previous schedule")
	}
}

func TestWeeklyRejectedFileIsAtomic(t *testing.T) {
	r, _, _ := testRecorder(t)
	r.SetPlan(model.RecordingPlan{DeviceID: "second", Enabled: true})
	file := filepath.Join(t.TempDir(), "broken.json")
	bad := `[{"device_id":"test","enabled":false,"schedule":` + weeklyFixture + `},
		{"device_id":"second","enabled":true,"schedule":{"enabled":true,"periods":[{"days":[7],"start":"12:00","end":"13:00"}]}}]`
	if err := os.WriteFile(file+".recording.json", []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.LoadPlans(file); err == nil || !strings.Contains(err.Error(), "第 1 个时段") {
		t.Fatal("bad period was not reported")
	}
	if p, _ := r.Plan("test"); !p.Enabled || r.Schedule("test").Enabled || r.plansFile != "" {
		t.Fatal("invalid file partially replaced an existing plan")
	}
}
