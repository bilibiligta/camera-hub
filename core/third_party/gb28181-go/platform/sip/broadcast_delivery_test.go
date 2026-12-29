package sip

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ghettovoice/gosip/sip"
	"github.com/mickeyzzc/gb28181-go/platform"
)

func TestBroadcastRegistrationBinding(t *testing.T) {
	devices := platform.NewDeviceManager(time.Minute)
	devices.Register(&platform.Device{ID: "camera", NetAddr: "127.0.0.1:5001"})
	responder := &dispatchResponder{}
	bs := &broadcastSession{done: make(chan struct{})}
	s := &Server{gosipSrv: responder, deviceMgr: devices, broadcasts: map[string]*broadcastSession{"camera": bs}}
	req := sip.NewRequest("", sip.INVITE, &sip.SipUri{FHost: "localhost"}, "SIP/2.0", nil,
		"v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio 0 RTP/AVP 8\r\n", nil)
	req.SetSource("127.0.0.2:5001")
	if !s.answerBroadcastInvite(req, nil, "camera", "hub") || responder.status != 403 || bs.answering || s.broadcasts["camera"] != bs {
		t.Fatal("unregistered peer consumed the armed dialog")
	}
	// The legitimate peer may signal from a new UDP port. It should now
	// reach SDP validation (port zero), not be rejected on identity.
	req.SetSource("127.0.0.1:5002")
	if !s.answerBroadcastInvite(req, nil, "camera", "hub") || responder.status != 488 || !bs.answering {
		t.Fatal("registered IP was rejected after changing port")
	}
	for _, transport := range []string{"RTP/AVP", "TCP/RTP/AVP"} {
		socket := &voiceSocket{offer: voiceOffer{host: "127.0.0.2", port: 9000, transport: transport, setup: "active"}}
		if socket.bind("127.0.0.1:5002") == "" {
			socket.close()
			t.Fatal("accepted a different media host")
		}
	}
}

func TestBroadcastFinalWriteConfirmation(t *testing.T) {
	for _, action := range []string{"sent", "failed", "canceled"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				writer, reader := net.Pipe()
				defer reader.Close()
				defer writer.Close()
				bs := &broadcastSession{writes: make(chan broadcastWrite), done: make(chan struct{})}
				h := &BroadcastHandle{session: bs, done: bs.done}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go func() {
					defer close(bs.done)
					runBroadcastSender(ctx, &voiceSocket{conn: writer, offer: voiceOffer{codec: "PCMA", pt: 8}}, 1, nil, bs.writes, nil, nil)
				}()
				result := make(chan error, 1)
				go func() { result <- h.WriteFrame(ctx, make([]byte, 160)) }()
				time.Sleep(21 * time.Millisecond)
				synctest.Wait()
				select {
				case <-result:
					t.Fatal("success or failure before socket completed")
				default:
				}
				switch action {
				case "sent":
					if _, err := io.ReadFull(reader, make([]byte, 172)); err != nil {
						t.Fatal(err)
					}
					if err := <-result; err != nil {
						t.Fatal(err)
					}
				case "failed":
					reader.Close()
					if !errors.Is(<-result, net.ErrClosed) {
						t.Fatal("last frame failure lost")
					}
				case "canceled":
					cancel()
					if !errors.Is(<-result, context.Canceled) {
						t.Fatal("cancellation lost")
					}
				}
			})
		})
	}
}
