package api

import (
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/record"
)

func TestEmbedSystemNumericOnly(t *testing.T) {
	h := &Hub{recorder: record.NewRecorder(nil, nil, model.RecordConfig{Dir: t.TempDir()})}
	out := h.embedSystemStatus()
	if out["uptime_seconds"].(int64) < 0 || out["goroutines"].(int) <= 0 || out["memory_mib"].(float64) < 0 {
		t.Fatal("invalid process counters")
	}
	for k, v := range out {
		switch k {
		case "uptime_seconds", "goroutines", "memory_mib", "host_load_1m", "disk_total_gib", "disk_free_gib", "disk_used_percent":
		default:
			t.Fatal("unexpected host metadata")
		}
		switch v.(type) {
		case int, int64, float64:
		default:
			t.Fatal("non-numeric host metadata")
		}
	}
	if runtime.GOOS == "linux" {
		// A local temporary directory and a nonexistent path must be distinguished.
		if v := embedReadHost(h.Recorder()); v.total <= 0 || v.used < 0 || v.used > 100 {
			t.Fatal("filesystem probe failed")
		}
		rec := record.NewRecorder(nil, nil, model.RecordConfig{Dir: t.TempDir() + "/missing"})
		if embedReadHost(rec).total != 0 {
			t.Fatal("reported capacity for missing directory")
		}
	}
}

func TestEmbedSystemDiskUnits(t *testing.T) {
	v := hostNumbers{loadOK: true, load: 1.25}
	v.disk(8<<18, 3<<18, 2<<18, 4096)
	out := map[string]any{}
	v.appendTo(out)
	if out["disk_total_gib"] != 8.0 || out["disk_free_gib"] != 2.0 || out["disk_used_percent"] != 62.5 || out["host_load_1m"] != 1.25 {
		t.Fatal("incorrect storage units, reserved space, or load")
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), -1} {
		out = map[string]any{}
		v = hostNumbers{loadOK: true, load: bad}
		v.disk(1, 2, 1, 4096)
		v.appendTo(out)
		if len(out) != 0 {
			t.Fatal("invalid measurements exposed")
		}
	}
}

func TestEmbedSystemProbeBounded(t *testing.T) {
	var sampler hostSampler
	var calls atomic.Int32
	release := make(chan struct{})
	rec := new(record.Recorder)
	probe := func(*record.Recorder) hostNumbers {
		calls.Add(1)
		<-release
		return hostNumbers{total: 9}
	}
	if sampler.read(rec, probe, time.Millisecond).total != 0 {
		t.Fatal("blocked probe reported a value")
	}
	var readers sync.WaitGroup
	for range 40 {
		readers.Go(func() { sampler.read(rec, probe, time.Millisecond) })
	}
	readers.Wait()
	close(release)
	<-sampler.last.done
	if sampler.read(rec, probe, time.Second).total != 9 || calls.Load() != 1 {
		t.Fatal("probe duplicated while blocked or cached result discarded")
	}
	sampler.last.updated = time.Now().Add(-31 * time.Second)
	sampler.read(rec, probe, time.Second)
	if calls.Load() != 2 {
		t.Fatal("cache did not expire")
	}
	sampler.read(new(record.Recorder), probe, time.Second)
	if calls.Load() != 3 {
		t.Fatal("shared disk data with a different recorder")
	}
}
