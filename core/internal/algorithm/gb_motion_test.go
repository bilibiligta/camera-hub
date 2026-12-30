package algorithm

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/model"
)

type gbMotionSource struct {
	*fakeSource
	since time.Time
}

func (s *gbMotionSource) AlarmAcceptedAt() time.Time { return s.since }

func TestGBMotionCoverageNeedsCurrentAlarm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg, _ := activeRegistry(t)
		reg.SetEnabledInternal(true)
		a := &gbMotionSource{fakeSource: camera("gb", model.ProtocolGB28181)}
		b := camera("other", model.ProtocolGB28181)
		in := inputsFor(b)
		in["gb"] = Input{Device: a.Device(), Adapter: a, Relay: a}
		out := make(chan model.Event, 1)
		check := func(covered bool) {
			t.Helper()
			reg.Sync(t.Context(), in, selectedFallback(t, `{"gb":["local-motion","local-sound"],"other":["local-motion"]}`), out)
			synctest.Wait()
			native, local := reg.Coverage()
			if slices.Contains(native["gb"], model.EventMotion) != covered || slices.Contains(local["gb"], "local-motion") == covered ||
				!slices.Contains(local["gb"], "local-sound") || !slices.Contains(local["other"], "local-motion") || a.subscriptionCount() != 0 {
				t.Fatalf("wrong coverage: %v %v", native, local)
			}
		}
		check(false)
		reg.ObserveGBMotion("gb", a, time.Now())
		check(false)
		a.since = time.Now()
		reg.ObserveGBMotion("gb", a, a.since.Add(-time.Second))
		check(false)
		reg.ObserveGBMotion("gb", a, time.Now())
		if !reg.RefreshCoverage() {
			t.Fatal("missing reschedule after confirmed SIP alarm")
		}
		check(true)
		check(true)
		time.Sleep(time.Second)
		a.since = time.Now()
		reg.Coverage()
		if !reg.RefreshCoverage() {
			t.Fatal("renewed subscription retained old proof")
		}
		check(false)
		reg.ObserveGBMotion("gb", a, time.Now())
		check(true)
		a.since = time.Time{}
		check(false)
	})
}
