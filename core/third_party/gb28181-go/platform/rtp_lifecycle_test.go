package platform

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

func TestReceiverExit(t *testing.T) {
	for _, stop := range []string{"cancel", "eof", "stop"} {
		t.Run(stop, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := net.Pipe()
				defer reader.Close()
				defer writer.Close()
				r := NewReceiver("", nil, nil)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if err := r.Start(ctx, reader); err != nil {
					t.Fatal(err)
				}
				defer r.Stop()
				synctest.Wait()
				switch stop {
				case "cancel":
					cancel()
				case "eof":
					writer.Close()
				case "stop":
					_ = r.Stop()
				}
				select {
				case <-r.done:
				case <-time.After(time.Second):
					t.Fatal("regression receiver exit failed to signal completion")
				}
				synctest.Wait()
				if r.running.Load() {
					t.Fatal("receiver still running")
				}
			})
		})
	}
}

func TestReceiverStopDuringDelivery(t *testing.T) {
	reader, writer := net.Pipe()
	defer reader.Close()
	defer writer.Close()
	r := NewReceiver("", nil, nil)
	if err := r.Start(t.Context(), reader); err != nil {
		t.Fatal(err)
	}
	// Delivery callbacks run under this lock. A stop must not require a
	// callback to finish before it can release the transport.
	r.jitterBufferMu.Lock()
	stopped := make(chan struct{})
	go func() {
		_ = r.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		r.jitterBufferMu.Unlock()
	case <-time.After(500 * time.Millisecond):
		r.jitterBufferMu.Unlock()
		<-stopped
		t.Fatal("regression receiver shutdown blocked on delivery statistics")
	}
}

func TestTCPAttachmentLifecycle(t *testing.T) {
	sm := NewSessionManager(NewPortManager(1, 1), "hub")
	sm.SetMediaTransport(func() string { return MediaTCPActive })
	defer sm.StopAll()
	ch := &Channel{ID: "channel"}
	for _, late := range []bool{true, false} {
		if _, err := sm.Invite(ch, "", "", nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		sess := sm.sessions[ch.ID]
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := sm.ConnectActiveTCPContext(ctx, ch.ID, nil); !errors.Is(err, context.Canceled) {
			t.Fatal("canceled dial proceeded to SDP handling")
		}
		reader, writer := net.Pipe()
		if late {
			_ = sm.Bye(ch.ID)
		}
		err := sess.attachTCP(reader, TCPModeAuto)
		if late && !errors.Is(err, net.ErrClosed) || !late && err != nil {
			t.Fatal("unexpected attachment result")
		}
		_ = sm.Bye(ch.ID)
		if sess.receiver.Running() || sm.SessionCount() != 0 {
			t.Fatal("receiver survived teardown")
		}
		_ = writer.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := writer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatal("connection survived teardown")
		}
		writer.Close()
	}
}
