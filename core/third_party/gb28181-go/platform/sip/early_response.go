package sip

import (
	"github.com/ghettovoice/gosip/sip"
	"github.com/ghettovoice/gosip/transaction"
)

// gosip a6de91233408 transaction.Layer.Request sends in tx.Init before
// inserting the transaction. A fast reply can otherwise be classified as
// unmatched and discarded. Use gosip's own key, never a device-wide lock.
func (s *Server) trackedRequest(send func(sip.Request) (sip.ClientTransaction, error), req sip.Request) (sip.ClientTransaction, error) {
	key, err := transaction.MakeClientTxKey(req)
	if err != nil {
		return nil, err
	}
	registered := make(chan struct{})
	s.starting.Store(key, registered)
	defer func() {
		s.starting.Delete(key)
		close(registered)
	}()
	return send(req)
}

// The transport mapper runs on the receive path before transaction lookup.
// Only a reply to the exact request still being sent needs to wait. The
// send completes on transaction registration, not on receiving an answer.
func (s *Server) afterRegistration(msg sip.Message) sip.Message {
	if resp, ok := msg.(sip.Response); ok {
		if key, err := transaction.MakeClientTxKey(resp); err == nil {
			if registered, found := s.starting.Load(key); found {
				<-registered.(chan struct{})
			}
		}
	}
	return msg
}
