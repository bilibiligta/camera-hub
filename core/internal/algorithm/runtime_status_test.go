package algorithm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"camera-hub/internal/model"
)

func TestRunningNeedsRecentSampleNotAlarm(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	k := jobKey{kind: localAnalysis, id: "example", name: "local-sound"}
	j := &job{ctx: ctx, samples: map[string]time.Time{}}
	r := &Registry{jobs: map[jobKey]*job{k: j}}
	if len(r.Running()) != 0 {
		t.Fatal("scheduled job reported as processing")
	}
	out := make(chan model.Event, 1)
	err := analyze(ctx, bytes.NewReader(make([]byte, 8000)), k.id, model.AlgorithmConfig{Model: k.name}, out, nil, func(kind string) { j.samples[kind] = time.Now() })
	if !errors.Is(err, io.EOF) || len(out) != 0 || len(r.Running()[k.id]) != 1 {
		t.Fatal("silence should confirm processing without an alarm")
	}
	j.samples[k.name] = time.Now().Add(-analysisFrameTimeout)
	if len(r.Running()) != 0 {
		t.Fatal("stale sample still active")
	}
	j.samples[k.name] = time.Now()
	cancel()
	if len(r.Running()) != 0 {
		t.Fatal("cancelled job still active")
	}
}
