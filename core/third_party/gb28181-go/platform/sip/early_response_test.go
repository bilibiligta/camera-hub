package sip

import (
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"

	"github.com/ghettovoice/gosip/sip"
	"github.com/ghettovoice/gosip/transaction"
)

type fastPeer struct {
	in      chan sip.Message
	sent    chan sip.Request
	release chan struct{}
}

func TestEarlyResponseSendFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{cfg: Config{ServerID: "hub"}}
		to := &sip.SipUri{FHost: "localhost", FUser: sip.String{Str: "device"}}
		request := func() sip.Request {
			req, err := s.buildRequest(sip.MESSAGE, "localhost", s.newTaggedFrom("localhost"), &sip.Address{Uri: to}, to, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			return req
		}
		req, other := request(), request()
		reply := sip.NewResponseFromRequest("", req, 400, "fixture", "")
		unrelated := sip.NewResponseFromRequest("", other, 400, "fixture", "")
		done := make(chan sip.Message, 1)
		failed := errors.New("send failed")
		_, err := s.trackedRequest(func(sip.Request) (sip.ClientTransaction, error) {
			go func() { done <- s.afterRegistration(reply) }()
			synctest.Wait()
			if len(done) != 0 || s.afterRegistration(unrelated) != unrelated || s.afterRegistration(req) != req {
				t.Fatal("response wait was not isolated by transaction")
			}
			return nil, failed
		}, req)
		if err != failed || <-done != reply {
			t.Fatal("failed send left the response blocked")
		}
		s.starting.Range(func(_, _ any) bool {
			t.Fatal("failed send left a transaction behind")
			return false
		})
	})
}

func (p *fastPeer) Messages() <-chan sip.Message { return p.in }
func (*fastPeer) IsReliable(string) bool         { return false }
func (*fastPeer) IsStreamed(string) bool         { return false }
func (p *fastPeer) Send(msg sip.Message) error {
	p.sent <- msg.(sip.Request)
	<-p.release
	return nil
}

// Deliver the provisional and final replies before the original UDP send
// returns. The real gosip transaction layer must see both in order.
func TestEarlyFinalResponse(t *testing.T) {
	for _, method := range []sip.RequestMethod{sip.MESSAGE, sip.SUBSCRIBE} {
		t.Run(string(method), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &Server{cfg: Config{ServerID: "hub"}}
				to := &sip.SipUri{FHost: "localhost", FUser: sip.String{Str: "device"}}
				req, err := s.buildRequest(method, "localhost", s.newTaggedFrom("localhost"), &sip.Address{Uri: to}, to, "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				peer := &fastPeer{make(chan sip.Message), make(chan sip.Request), make(chan struct{})}
				layer := transaction.NewLayer(peer, SlogLogger(slog.Default()))
				defer func() { layer.Cancel(); <-layer.Done() }()
				result := make(chan sip.ClientTransaction, 1)
				go func() {
					tx, _ := s.trackedRequest(layer.Request, req)
					result <- tx
				}()
				wire := <-peer.sent
				unmatched := make(chan sip.Response, 2)
				go func() {
					for resp := range layer.Responses() {
						unmatched <- resp
					}
				}()
				go func() {
					for _, code := range []sip.StatusCode{100, 400} {
						resp := sip.NewResponseFromRequest("", wire, code, "fixture", "")
						peer.in <- s.afterRegistration(resp)
					}
				}()
				synctest.Wait()
				close(peer.release)
				tx := <-result
				synctest.Wait()
				if tx == nil || len(unmatched) != 0 {
					t.Fatal("fast reply escaped the client transaction")
				}
				for _, code := range []sip.StatusCode{100, 400} {
					select {
					case resp := <-tx.Responses():
						if resp == nil || resp.StatusCode() != code {
							t.Fatal("response sequence changed")
						}
					default:
						t.Fatal("missing transaction response")
					}
				}
			})
		})
	}
}
