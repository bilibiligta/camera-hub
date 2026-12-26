package sip

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ghettovoice/gosip"
	"github.com/ghettovoice/gosip/sip"
	"github.com/ghettovoice/gosip/transaction"
	"github.com/mickeyzzc/gb28181-go/platform"
)

type messageTransport struct{ sip.Transport }

func (messageTransport) IsReliable(string) bool { return true }
func (messageTransport) Send(sip.Message) error { return nil }

// GoSIP #91: a MESSAGE response may already be in the receive loop when
// server shutdown terminates its client transaction.
func TestLateMessageResponseAfterShutdown(t *testing.T) {
	for range 32 {
		req := sip.NewRequest("", sip.MESSAGE, &sip.SipUri{FHost: "localhost"}, "SIP/2.0", []sip.Header{
			&sip.CSeq{SeqNo: 1, MethodName: sip.MESSAGE},
		}, "", nil)
		tx, err := transaction.NewClientTx(req, messageTransport{}, slogAdapter{slog.Default()})
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Init(); err != nil {
			t.Fatal(err)
		}
		resp := sip.NewResponseFromRequest("", req, 200, "OK", "")
		tx.Terminate()
		_ = tx.Receive(resp)
		if _, ok := <-tx.Responses(); ok {
			t.Fatal("late response delivered after transaction shutdown")
		}
	}
}

type pendingInvite struct {
	sip.ClientTransaction
	responses chan sip.Response
	cancels   int
}

func (tx *pendingInvite) Responses() <-chan sip.Response { return tx.responses }
func (tx *pendingInvite) Cancel() error {
	tx.cancels++
	return nil
}

type memorySIP struct {
	gosip.Server
	tx *pendingInvite
}

func (s *memorySIP) Request(req sip.Request) (sip.ClientTransaction, error) {
	s.tx = &pendingInvite{responses: make(chan sip.Response, 1)}
	s.tx.responses <- sip.NewResponseFromRequest("", req, 100, "Trying", "")
	return s.tx, nil
}

func TestInviteCancelRecyclesReceiver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The active-mode offer reserves the only port without binding it.
		// No answer is accepted, so no connection is ever attempted.
		pm := platform.NewPortManager(1, 1)
		sm := platform.NewSessionManager(pm, "hub")
		defer sm.StopAll()
		s := NewServer(Config{ServerID: "hub", MediaTransport: platform.MediaTCPActive},
			platform.NewDeviceManager(time.Minute), sm, nil)
		stack := &memorySIP{}
		s.gosipSrv = stack
		ch := &platform.Channel{ID: "channel", DeviceID: "source"}
		for attempt := range 3 {
			ctx, cancel := context.WithCancel(t.Context())
			result := make(chan error, 1)
			go func() {
				result <- s.inviteCoreContext(ctx, ch.DeviceID, ch, net.JoinHostPort(ch.DeviceID, "1"), "hub", nil, nil)
			}()
			synctest.Wait()
			rcv := sm.GetReceiver(ch.ID)
			if rcv == nil || stack.tx == nil || len(stack.tx.responses) != 0 {
				cancel()
				t.Fatal("expected pending INVITE after provisional response")
			}
			want := context.Canceled
			if attempt == 1 {
				s.OnDeviceOffline(ch.DeviceID)
				want = net.ErrClosed
			} else {
				cancel()
			}
			select {
			case err := <-result:
				cancel()
				if !errors.Is(err, want) {
					t.Fatal("INVITE did not propagate cancellation")
				}
			case <-time.After(100 * time.Millisecond):
				cancel()
				t.Fatal("INVITE waited for transaction timeout")
			}
			if stack.tx.cancels != 1 || sm.SessionCount() != 0 || ch.Status.Load() != platform.ChannelIdle {
				t.Fatal("pending transaction or receiver survived cancellation")
			}
			select {
			case <-rcv.Done():
			default:
				t.Fatal("pending receiver was not retired")
			}
		}
	})
}

func TestInviteQueueCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{}
		const id = "channel"
		if !s.inviteMu.TryLock(id) {
			t.Fatal("initial lock failed")
		}
		defer s.inviteMu.Unlock(id)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- s.InviteChannelContext(ctx, "", id) }()
		synctest.Wait()
		cancel()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				t.Fatal("queued caller lost cancellation")
			}
		case <-time.After(time.Second):
			t.Fatal("queued caller could not leave independently")
		}
	})
}

func TestLateByePreservesReconnectedSession(t *testing.T) {
	sm := platform.NewSessionManager(platform.NewPortManager(1, 1), "hub")
	defer sm.StopAll()
	s := NewServer(Config{ServerID: "hub", MediaTransport: platform.MediaTCPActive},
		platform.NewDeviceManager(time.Minute), sm, nil)
	ch := &platform.Channel{ID: "channel", DeviceID: "source"}
	if _, err := sm.Invite(ch, "", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	receiver := sm.GetReceiver(ch.ID)
	request := func(method sip.RequestMethod, id sip.CallID) sip.Request {
		to := &sip.SipUri{FUser: sip.String{Str: ch.ID}}
		return sip.NewRequest("", method, to, "SIP/2.0", []sip.Header{
			&sip.ToHeader{Address: to}, &id,
		}, "", nil)
	}
	invite := request(sip.INVITE, "current")
	s.dialogs[ch.ID] = &inviteDialog{req: invite, resp: sip.NewResponseFromRequest("", invite, 200, "OK", "")}
	s.handleBye(request(sip.BYE, "previous"), nil)
	if sm.GetReceiver(ch.ID) != receiver || s.dialogs[ch.ID] == nil {
		t.Fatal("regression late BYE retired the replacement dialog")
	}
	s.handleBye(request(sip.BYE, "current"), nil)
	if sm.SessionCount() != 0 || s.dialogs[ch.ID] != nil {
		t.Fatal("matching BYE did not release the session")
	}
}

func TestCanceledTalkDoesNotStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := &Server{}
	if err := s.StartTalkContext(ctx, "", "", ""); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled audio INVITE reached the transport")
	}
}
