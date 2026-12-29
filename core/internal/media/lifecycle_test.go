package media

import (
	"context"
	"errors"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/pion/rtp"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type waitingContext struct {
	context.Context
	seen chan struct{}
	once sync.Once
}

func (w *waitingContext) Done() <-chan struct{} {
	w.once.Do(func() { close(w.seen) })
	return w.Context.Done()
}

func TestPoolAbortedOpenerReleasesWaiters(t *testing.T) {
	for _, mode := range []string{"panic", "goexit"} {
		t.Run(mode, func(t *testing.T) {
			var pool Pool
			started, abort := make(chan struct{}), make(chan struct{})
			exited := make(chan any, 1)
			go func() {
				defer func() { exited <- recover() }()
				pool.Open(t.Context(), "main", func(ctx context.Context) (*Input, error) {
					close(started)
					<-abort
					if mode == "panic" {
						panic("opener")
					}
					runtime.Goexit()
					return nil, nil
				})
			}()
			<-started
			waiter := &waitingContext{Context: t.Context(), seen: make(chan struct{})}
			result := make(chan error, 1)
			go func() {
				_, err := pool.Open(waiter, "main", func(context.Context) (*Input, error) { return nil, ErrClosed })
				result <- err
			}()
			<-waiter.seen
			close(abort)
			if v := <-exited; (v == "opener") != (mode == "panic") {
				t.Fatal("unexpected panic handling")
			}
			select {
			case err := <-result:
				if !errors.Is(err, ErrSource) {
					t.Fatalf("waiter error: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("waiter blocked after opener exited")
			}
			defer pool.Close()
			if _, err := pool.Open(t.Context(), "main", func(context.Context) (*Input, error) { return testFeed(t), nil }); err != nil {
				t.Fatal("aborted setup prevented reopen")
			}
		})
	}
}

func TestPoolCancelDoesNotPoisonWaitingClient(t *testing.T) {
	var pool Pool
	defer pool.Close()
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		_, err := pool.Open(first, "main", func(ctx context.Context) (*Input, error) { close(started); <-ctx.Done(); return nil, ErrSource })
		ended <- err
	}()
	<-started
	waiter := &waitingContext{Context: t.Context(), seen: make(chan struct{})}
	next := make(chan error, 1)
	go func() {
		_, err := pool.Open(waiter, "main", func(context.Context) (*Input, error) { return testFeed(t), nil })
		next <- err
	}()
	<-waiter.seen
	cancel()
	if err := <-ended; err == nil {
		t.Fatal("opener must exit")
	}
	if err := <-next; err != nil {
		t.Fatal("second reader inherited a cancelled setup")
	}
}

func TestPoolReopenAfterUpstreamStops(t *testing.T) {
	var p Pool
	defer p.Close()
	var closed atomic.Int32
	for range 30 {
		release := make(chan struct{})
		st, err := p.Open(t.Context(), "main", func(context.Context) (*Input, error) {
			in := testFeed(t)
			in.Run = func(ctx context.Context, send Sink) error {
				select {
				case <-release:
					return ErrClosed
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			in.Close = func() { closed.Add(1) }
			return in, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		unsub := st.Subscribe(func(*description.Media, *rtp.Packet) {})
		close(release)
		select {
		case <-st.Done():
		case <-time.After(time.Second):
			t.Fatal("upstream stopped but stream remained alive")
		}
		unsub()
	}
	p.Close()
	if closed.Load() != 30 {
		t.Fatal("input release imbalance")
	}
	if _, err := p.Open(t.Context(), "main", nil); !errors.Is(err, ErrClosed) {
		t.Fatal("reopened a closed pool")
	}
}

func TestVideoStallIgnoresAudioOnlySourcesAndKeepalives(t *testing.T) {
	now := time.Now()
	s := &Stream{started: now.Add(-time.Minute), life: t.Context()}
	if s.videoStalled(now) {
		t.Fatal("audio-only session treated as stalled video")
	}
	s.expectVideo = true
	if !s.videoStalled(now) {
		t.Fatal("missing first packet not detected")
	}
	video := &description.Media{Type: description.MediaTypeVideo}
	s.publish(video, &rtp.Packet{})
	if !s.videoStalled(now) {
		t.Fatal("empty packet counted as video")
	}
	s.publish(video, &rtp.Packet{Payload: []byte{1}})
	if s.videoStalled(now) {
		t.Fatal("active video marked frozen")
	}
	s.publish(&description.Media{Type: description.MediaTypeAudio}, &rtp.Packet{Payload: []byte{1}})
	if !s.videoStalled(now.Add(17 * time.Second)) {
		t.Fatal("audio masked a stalled video track")
	}
}
