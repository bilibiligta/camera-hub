package api

import (
	"math"
	"runtime"
	"runtime/metrics"
	"sync"
	"time"
	"weak"

	"camera-hub/internal/record"
)

var (
	embedStarted   = time.Now()
	embedHostCache hostSampler
	// Only supported hosts install a probe. Missing fields mean unavailable, not zero.
	embedReadHost func(*record.Recorder) hostNumbers
)

type hostNumbers struct {
	load              float64
	loadOK            bool
	total, free, used float64
}

// Record the filesystem containing the recordings, not the directory size or
// retention quota. Available blocks exclude the filesystem's root reservation.
func (v *hostNumbers) disk(blocks, free, available uint64, size int64) {
	if blocks == 0 || free > blocks || available > free || size <= 0 {
		return
	}
	v.total = float64(blocks) * float64(size) / (1 << 30)
	v.free = float64(available) * float64(size) / (1 << 30)
	v.used = float64(blocks-free) * 100 / float64(blocks)
}

func (v hostNumbers) appendTo(out map[string]any) {
	if v.loadOK && v.load >= 0 && !math.IsInf(v.load, 0) {
		out["host_load_1m"] = v.load
	}
	if v.total > 0 {
		out["disk_total_gib"] = math.Round(v.total*100) / 100
		out["disk_free_gib"] = math.Round(v.free*100) / 100
		out["disk_used_percent"] = math.Round(v.used*100) / 100
	}
}

type hostSample struct {
	key     weak.Pointer[record.Recorder]
	done    chan struct{}
	updated time.Time
	values  hostNumbers
}

type hostSampler struct {
	mu   sync.Mutex
	last *hostSample
}

// A stalled filesystem syscall cannot be cancelled. Never start a second
// probe until it finishes, even when the requesting client has timed out.
func (s *hostSampler) read(rec *record.Recorder, probe func(*record.Recorder) hostNumbers, timeout time.Duration) hostNumbers {
	if probe == nil {
		return hostNumbers{}
	}
	key := weak.Make(rec)
	s.mu.Lock()
	p := s.last
	if p != nil {
		select {
		case <-p.done:
			if p.key == key && time.Since(p.updated) < 30*time.Second {
				s.mu.Unlock()
				return p.values
			}
		default:
			s.mu.Unlock()
			return hostNumbers{}
		}
	}
	p = &hostSample{key: key, done: make(chan struct{})}
	s.last = p
	s.mu.Unlock()
	go func() {
		p.values = probe(rec)
		p.updated = time.Now()
		close(p.done)
	}()
	select {
	case <-p.done:
		return p.values
	case <-time.After(timeout):
		return hostNumbers{}
	}
}

func (h *Hub) embedSystemStatus() map[string]any {
	// Read the Go heap object bytes, not host RAM or process RSS.
	m := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(m)
	out := map[string]any{
		"uptime_seconds": int64(time.Since(embedStarted) / time.Second),
		"goroutines":     runtime.NumGoroutine(),
	}
	if m[0].Value.Kind() == metrics.KindUint64 {
		out["memory_mib"] = math.Round(float64(m[0].Value.Uint64())*100/(1<<20)) / 100
	}
	embedHostCache.read(h.Recorder(), embedReadHost, 100*time.Millisecond).appendTo(out)
	return out
}
