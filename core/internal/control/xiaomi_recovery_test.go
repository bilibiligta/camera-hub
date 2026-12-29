package control

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

type interruptedSpeaker struct {
	*liveAdapter
	lost    atomic.Bool
	reopens atomic.Int32
	block   chan struct{}
	replay  chan struct{}
}

func (s *interruptedSpeaker) WriteTalkAudio(ctx context.Context, data []byte) error {
	if s.lost.Load() {
		return protocol.ErrRelayInterrupted
	}
	if s.replay != nil {
		close(s.replay)
		<-ctx.Done()
		return ctx.Err()
	}
	return s.liveAdapter.WriteTalkAudio(ctx, data)
}

func TestXiaomiStopDuringWrite(t *testing.T) {
	for _, name := range []string{"manual", "scheduled", "recovered"} {
		t.Run(name, func(t *testing.T) { checkStopDuringWrite(t, name) })
	}
}

func checkStopDuringWrite(t *testing.T, name string) {
	ctx, s, c := interruptedTalk(t)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	write := func() error { return c.WriteAudio(ctx, "test", make([]byte, 160)) }
	want := context.Canceled
	if name == "scheduled" {
		task, err := c.StartScheduled(ctx, "test", "scheduled-fixture")
		if err != nil {
			t.Fatal(err)
		}
		write = func() error { return c.WriteScheduled(ctx, task, make([]byte, 160)) }
		want = model.ErrDisabled
	} else if err := c.Start(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	s.lost.Store(name == "recovered")
	s.replay = make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- write() }()
	select {
	case <-s.replay:
	case <-time.After(2 * time.Second):
		t.Fatal("frame was not attempted")
	}
	c.safety.StopAll()
	stopped := make(chan struct{})
	go func() {
		c.ForceStopAll()
		close(stopped)
	}()
	select {
	case <-stopped:
		if err := <-done; !errors.Is(err, want) || s.frames.Load() != 0 || s.ends.Load() != 1 {
			t.Fatal("frame was not canceled cleanly")
		}
	case <-time.After(time.Second):
		t.Fatal("stop did not cancel write")
	}
}

func (s *interruptedSpeaker) ReconnectTalk(ctx context.Context) error {
	s.reopens.Add(1)
	if s.block != nil {
		close(s.block)
		<-ctx.Done()
		return ctx.Err()
	}
	s.lost.Store(false)
	return nil
}

func interruptedTalk(t *testing.T) (context.Context, *interruptedSpeaker, *TalkController) {
	t.Helper()
	ctx, a, c, _ := liveControls(t, 30_000)
	a.device.Protocol = model.ProtocolXiaomi
	s := &interruptedSpeaker{liveAdapter: a}
	c.SetLookup(func(string) protocol.Adapter { return s })
	t.Cleanup(c.ForceStopAll)
	return ctx, s, c
}

func TestXiaomiAudioRecovery(t *testing.T) {
	ctx, s, c := interruptedTalk(t)
	if err := c.Start(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	s.lost.Store(true)
	if err := c.WriteAudio(ctx, "test", make([]byte, 160)); err != nil || s.frames.Load() != 1 || s.reopens.Load() != 1 {
		t.Fatal("manual frame not restored")
	}
	s.lost.Store(true)
	if err := c.WriteAudio(ctx, "test", make([]byte, 160)); !errors.Is(err, protocol.ErrRelayInterrupted) || s.reopens.Load() != 1 {
		t.Fatal("rapid reconnect loop")
	}
	if err := c.Stop(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	task, err := c.StartScheduled(t.Context(), "test", "scheduled-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.WriteScheduled(t.Context(), task, make([]byte, 160)); err != nil || s.frames.Load() != 2 || s.reopens.Load() != 2 {
		t.Fatal("scheduled frame not restored")
	}
	c.StopScheduled(task)
	if s.ends.Load() != 2 {
		t.Fatal("session leak")
	}
}

func TestXiaomiStopDuringRecovery(t *testing.T) {
	ctx, s, c := interruptedTalk(t)
	if err := c.Start(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	s.lost.Store(true)
	s.block = make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- c.WriteAudio(ctx, "test", make([]byte, 160)) }()
	select {
	case <-s.block:
	case <-time.After(2 * time.Second):
		t.Fatal("no recovery")
	}
	c.safety.StopAll()
	go c.ForceStopAll()
	select {
	case err := <-done:
		if err == nil || s.frames.Load() != 0 {
			t.Fatal("audio escaped after safety stop")
		}
	case <-time.After(time.Second):
		t.Fatal("stop did not cancel recovery")
	}
}
