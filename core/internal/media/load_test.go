package media

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/pion/rtp"
)

func BenchmarkNativeFanout(b *testing.B) {
	for _, count := range []int{1, 4, 10} {
		b.Run(fmt.Sprintf("%d-viewers", count), func(b *testing.B) {
			s := &Stream{life: context.Background(), sinks: map[uint64]Sink{}}
			counter := 0
			for range count {
				s.Subscribe(func(_ *description.Media, p *rtp.Packet) { counter += len(p.Payload) })
			}
			packet := &rtp.Packet{Payload: make([]byte, 1100)}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				s.publish(nil, packet)
			}
			if counter != count*1100*b.N {
				b.Fatal("lost packet")
			}
		})
	}
}

func TestNoAllocationPerRTPPacket(t *testing.T) {
	s := &Stream{life: context.Background(), sinks: map[uint64]Sink{}}
	counter := 0
	for range 10 {
		s.Subscribe(func(_ *description.Media, _ *rtp.Packet) { counter++ })
	}
	packet := &rtp.Packet{Payload: make([]byte, 1100)}
	allocs := testing.AllocsPerRun(500, func() { s.publish(nil, packet) })
	if allocs > 0 || counter != 5010 {
		t.Fatalf("per-packet allocations %.1f, delivered %d", allocs, counter)
	}
}

func TestConcurrentChangesAndShutdown(t *testing.T) {
	var pool Pool
	var opens, closed, read atomic.Int32
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				st, err := pool.Open(ctx, fmt.Sprint(i), func(context.Context) (*Input, error) {
					opens.Add(1)
					in := testFeed(t)
					in.Close = func() { closed.Add(1) }
					return in, nil
				})
				if err != nil {
					t.Error(err)
					return
				}
				for range 50 {
					detach := st.Subscribe(func(_ *description.Media, _ *rtp.Packet) { read.Add(1) })
					detach()
				}
				ch := make(chan struct{}, 1)
				detach := st.Subscribe(func(_ *description.Media, _ *rtp.Packet) {
					select {
					case ch <- struct{}{}:
					default:
					}
				})
				select {
				case <-ctx.Done():
					t.Error("no packet")
				case <-ch:
				}
				detach()
			}()
		}
	}
	wg.Wait()
	pool.Close()
	if opens.Load() != 10 || closed.Load() != 10 {
		t.Fatalf("opened %d closed %d", opens.Load(), closed.Load())
	}
}
