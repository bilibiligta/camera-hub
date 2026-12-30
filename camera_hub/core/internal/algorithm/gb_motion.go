package algorithm

import (
	"reflect"
	"time"

	"camera-hub/internal/model"
)

type gbAlarmSource interface {
	Source
	AlarmAcceptedAt() time.Time
}

type gbMotionProof struct {
	source gbAlarmSource
	since  time.Time
}

// SIP 已由国标服务接收。复用现有覆盖巡检，不额外订阅、点流或启动常驻协程。
func (r *Registry) ObserveGBMotion(id string, source Source, received time.Time) {
	gb, ok := source.(gbAlarmSource)
	if !ok || !reflect.ValueOf(gb).Comparable() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	since := gb.AlarmAcceptedAt()
	if since.IsZero() || received.Before(since) || received.After(time.Now()) {
		return
	}
	proof := gbMotionProof{gb, since}
	if r.gbMotion[id] == proof {
		return
	}
	if r.gbMotion == nil {
		r.gbMotion = make(map[string]gbMotionProof)
	}
	r.gbMotion[id] = proof
	r.coverageChanged = true
}

func (r *Registry) expireGBMotionLocked() {
	for id, proof := range r.gbMotion {
		if proof.source.AlarmAcceptedAt() != proof.since {
			delete(r.gbMotion, id)
			r.coverageChanged = true
		}
	}
}

func (r *Registry) gbMotionCoverage(inputs map[string]Input) map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.gbMotion) == 0 {
		return nil
	}
	covered := make(map[string]bool, len(r.gbMotion))
	for id, proof := range r.gbMotion {
		in := inputs[id]
		if in.Device == nil || !in.Device.Enabled || in.Device.Protocol != model.ProtocolGB28181 || in.Adapter != proof.source {
			delete(r.gbMotion, id)
			continue
		}
		covered[id] = true
	}
	return covered
}
