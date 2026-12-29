package sip

// GB/T 28181-2022 §9.12.1 voice broadcast delivery (issue #84): the
// platform announces the broadcast (信令1, A.2.5.5 Broadcast Notify);
// the audio-capable device acknowledges (A.2.6.11) and INVITEs back
// (信令5). This server answers that INVITE with its audio source
// address (信令13/14) and streams host-provided G.711 RTP to the
// device's offered address — the UAS mirror of talk.go's UAC intercom,
// sharing its SDP/BYE conventions.

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ghettovoice/gosip/sip"
	"github.com/mickeyzzc/gb28181-go/manscdp"
	"github.com/mickeyzzc/gb28181-go/platform"
	"github.com/pion/rtp"
)

// broadcastSession is one armed voice broadcast: the host's audio feed
// plus the dialog state captured when the device INVITEs back.
type broadcastSession struct {
	sourceID   string
	ssrc       string
	audio      <-chan []byte
	writes     chan broadcastWrite
	inviteReq  sip.Request
	inviteResp sip.Response
	cancel     context.CancelFunc
	ready      chan struct{}
	done       chan struct{}
	rejected   atomic.Value
	answering  bool
	// secured marks a GB35114-armed sender (level B/C negotiated on this
	// dialog).
	secured bool
}

type broadcastWrite struct {
	ctx  context.Context
	data []byte
	sent chan struct{}
}

// WriteFrame confirms the local RTP socket write, not remote playout.
func (h *BroadcastHandle) WriteFrame(ctx context.Context, frame []byte) error {
	if len(frame) != 160 {
		return fmt.Errorf("invalid G.711 frame size")
	}
	req := broadcastWrite{ctx: ctx, data: append([]byte(nil), frame...), sent: make(chan struct{})}
	select {
	case <-h.done:
		return net.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	case h.session.writes <- req:
	}
	select {
	case <-req.sent:
		return nil
	case <-h.done:
		return net.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// BroadcastHandle exposes the asynchronous voice-broadcast session.
type BroadcastHandle struct {
	s        *Server
	deviceID string
	notify   <-chan sip.Response
	ready    <-chan struct{}
	done     <-chan struct{}
	session  *broadcastSession
}

// Failure returns a fixed local diagnostic without device-provided fields.
func (h *BroadcastHandle) Failure() string {
	msg, _ := h.session.rejected.Load().(string)
	return msg
}

// Done closes when either endpoint tears down this specific dialog.
func (h *BroadcastHandle) Done() <-chan struct{} { return h.done }

// Ready closes when the device's INVITE session is up — audio pushed
// into the source channel flows from that point.
func (h *BroadcastHandle) Ready() <-chan struct{} {
	return h.ready
}

// WaitNotify returns the final status of the outgoing MESSAGE, or zero
// if no final response was matched. Only the numeric code leaves this layer.
// The caller supplies the overall deadline shared with the audio INVITE.
func (h *BroadcastHandle) WaitNotify(ctx context.Context) int {
	ready := h.ready
	var grace <-chan time.Time
	for {
		select {
		case resp, ok := <-h.notify:
			if !ok {
				return 0
			}
			if !resp.IsProvisional() {
				return int(resp.StatusCode())
			}
		case <-ready:
			// UDP packets can arrive out of order. Don't stall devices that
			// send a valid INVITE but no matchable MESSAGE response.
			ready = nil
			grace = time.After(250 * time.Millisecond)
		case <-grace:
			return 0
		case <-ctx.Done():
			return 0
		case <-h.done:
			return 0
		}
	}
}

// Secured reports whether this broadcast session negotiated GB35114
// media security (level B/C) with the device.
func (h *BroadcastHandle) Secured() bool {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	bs := h.s.broadcasts[h.deviceID]
	return bs != nil && bs.ready == h.ready && bs.secured
}

// bcastSN numbers the Broadcast notification MESSAGEs.
var bcastSN atomic.Int64

// StartBroadcast announces a voice broadcast to deviceID on behalf of
// sourceID (信令1) and arms the delivery: when the device INVITEs back
// (§9.12.1 信令5), the server answers with its audio source address and
// streams the frames popped from audio (one per 20 ms tick, ~160-byte
// G.711 frames recommended) as RTP/PCMA. Use WaitNotify to check the
// MESSAGE response and Ready to observe session establishment.
func (s *Server) StartBroadcast(deviceID, sourceID string, audio <-chan []byte) (*BroadcastHandle, error) {
	sn := int(bcastSN.Add(1))
	body := fmt.Sprintf(`<?xml version="1.0" encoding="GB2312"?>`+"\r\n"+
		`<Notify><CmdType>Broadcast</CmdType><SN>%d</SN><SourceID>%s</SourceID><TargetID>%s</TargetID></Notify>`+"\r\n",
		sn, sourceID, deviceID)
	// Arm first: a fast device may INVITE before Request returns.
	s.mu.Lock()
	if s.broadcasts[deviceID] != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("gb28181: broadcast already armed")
	}
	bs := &broadcastSession{
		sourceID: sourceID,
		ssrc:     manscdp.SSRC(false, s.cfg.ServerID, 7000+sn%1000),
		audio:    audio,
		writes:   make(chan broadcastWrite),
		ready:    make(chan struct{}),
		done:     make(chan struct{}),
	}
	s.broadcasts[deviceID] = bs
	s.mu.Unlock()
	tx, err := s.sendMessage(deviceID, []byte(body))
	if err != nil {
		_ = s.StopBroadcast(deviceID)
		return nil, fmt.Errorf("gb28181: send Broadcast notify: %w", err)
	}
	return &BroadcastHandle{s: s, deviceID: deviceID, notify: tx.Responses(), ready: bs.ready, done: bs.done, session: bs}, nil
}

// Caller holds s.mu. A remote BYE requires only a response, never another BYE.
func (s *Server) detachBroadcast(deviceID string) *broadcastSession {
	bs := s.broadcasts[deviceID]
	if bs != nil {
		delete(s.broadcasts, deviceID)
		if bs.cancel != nil {
			bs.cancel()
		}
		close(bs.done)
	}
	return bs
}

func (s *Server) stopBroadcastOnBye(req sip.Request) bool {
	callID, ok := req.CallID()
	if !ok {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for deviceID, bs := range s.broadcasts {
		if bs.inviteReq == nil {
			continue
		}
		if id, ok := bs.inviteReq.CallID(); ok && *id == *callID {
			s.detachBroadcast(deviceID)
			return true
		}
	}
	return false
}

// StopBroadcast tears the broadcast down: stops the audio sender and
// sends the in-dialog BYE (§9.12.1 信令17-20 simplified).
func (s *Server) StopBroadcast(deviceID string) error {
	s.mu.Lock()
	bs := s.detachBroadcast(deviceID)
	s.mu.Unlock()
	if bs == nil {
		// A simultaneous device BYE may have already detached this session.
		return nil
	}
	if bs.inviteReq != nil {
		return s.sendVoiceBye(bs.inviteReq, bs.inviteResp, true)
	}
	return nil
}

// answerBroadcastInvite serves the device's 信令5 audio-only INVITE when
// a broadcast is armed for it: 200 OK describing the platform's audio
// source socket, then the host-audio RTP sender toward the offered
// address. Returns false when the INVITE is not broadcast traffic (no
// armed session or not audio-only), leaving the caller's usual path.
func (s *Server) answerBroadcastInvite(req sip.Request, tx sip.ServerTransaction, deviceID, channelID string) bool {
	body := req.Body()
	if !isAudioOnlyOffer(body) {
		return false
	}
	s.mu.Lock()
	owner := deviceID
	bs := s.broadcasts[owner]
	if bs == nil {
		owner = channelID
		bs = s.broadcasts[owner]
	}
	s.mu.Unlock()
	if bs == nil {
		return false
	}
	// Device IDs in From/To are not proof of identity. Compare the actual
	// signaling peer to REGISTER, allowing a fresh SIP source port.
	dev, registered := s.deviceMgr.Device(owner)
	if !registered || dev.Status.Load() != platform.DeviceOnline {
		s.respond(req, tx, 403, "Forbidden", nil)
		return true
	}
	dev.Mu.RLock()
	peer := net.ParseIP(hostOfAddr(dev.NetAddr))
	dev.Mu.RUnlock()
	if peer == nil || !peer.Equal(net.ParseIP(hostOfAddr(req.Source()))) {
		s.respond(req, tx, 403, "Forbidden", nil)
		return true
	}
	s.mu.Lock()
	srv := s.gosipSrv
	if srv == nil || s.broadcasts[owner] != bs {
		s.mu.Unlock()
		return false
	}
	busy := bs.answering
	bs.answering = true
	s.mu.Unlock()
	if busy {
		s.respond(req, tx, 486, "Busy Here", nil)
		return true
	}
	offer, reason := parseVoiceOffer(body, true)
	// Some cameras advertise another interface in the reverse INVITE.
	// Never contact that address. Pin media to the already matched REGISTER
	// and signaling peer, retaining only the negotiated media port.
	if reason == "" && peer.To4() != nil && !peer.Equal(net.ParseIP(offer.host)) &&
		(offer.port >= 1024 || (offer.transport == "TCP/RTP/AVP" && offer.setup == "active")) {
		offer.host = peer.String()
	}
	socket := &voiceSocket{offer: offer}
	fail := func(detail string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, id := range []string{deviceID, channelID} {
			if s.broadcasts[id] == bs {
				bs.rejected.Store(detail)
				s.detachBroadcast(id)
				break
			}
		}
	}
	if reason == "" {
		reason = socket.bind(req.Source())
	}
	if reason != "" {
		s.respond(req, tx, 488, "Not Acceptable Here", nil)
		fail(reason + "（平台返回 SIP 488）")
		return true
	}
	serverHost := s.localIPFor(req.Source())
	// Use the same GB live SSRC in the answer and every outgoing RTP packet.
	ssrcNum, _ := strconv.ParseUint(bs.ssrc, 10, 32)
	sdp := fmt.Sprintf("v=0\r\no=- 0 0 IN IP4 %s\r\ns=Play\r\nc=IN IP4 %s\r\nt=0 0\r\n"+
		"%sy=%s\r\n", serverHost, serverHost, offer.answer(socket.port), bs.ssrc)
	// GB35114 B/C on platform-sent broadcast audio: the answer carries the
	// a=security attribute (with the sealed VEK at C) and the sender arms
	// the cryptor/signer. A C-level failure fails closed (488) rather than
	// streaming plaintext.
	var bcCryptor platform.RTPCryptor
	var bcSigner func(au []byte, ssrc, timestamp uint32) ([]byte, error)
	var secured bool
	if neg, ok := s.cfg.RegisterAuthenticator.(MediaSecurityNegotiator); ok && neg != nil {
		answerValue, encrypt, sign, err := neg.NewMediaEncryptor(deviceID)
		if err != nil {
			fail("广播媒体安全协商失败（平台返回 SIP 488）")
			socket.close()
			s.respond(req, tx, sip.StatusCode(488), "Not Acceptable Here", nil)
			return true
		}
		if answerValue != "" {
			sdp += "a=security:" + answerValue + "\r\n"
			bcCryptor, bcSigner = encrypt, sign
			secured = true
		}
	}
	resp := sip.NewResponseFromRequest("", req, sip.StatusCode(200), "OK", sdp)
	if to, ok := resp.To(); ok {
		if to.Params == nil {
			to.Params = sip.NewParams()
		}
		if !to.Params.Has("tag") {
			to.Params.Add("tag", sip.String{Str: fmt.Sprintf("%08x", randUint32())})
		}
	}
	_, portNum, _ := parseSIPListen(s.cfg.SIPListen)
	localPort := sip.Port(portNum)
	resp.AppendHeader(&sip.ContactHeader{Address: &sip.SipUri{
		FUser: sip.String{Str: s.cfg.ServerID}, FHost: serverHost, FPort: &localPort,
		FUriParams: s.deviceTransportParams(deviceID),
	}})
	ct := sip.ContentType("application/sdp")
	resp.AppendHeader(&ct)
	if _, err := srv.Respond(resp); err != nil {
		fail("平台发送回邀应答失败")
		socket.close()
		if bcCryptor != nil {
			bcCryptor.Zero()
		}
		return true
	}

	s.mu.Lock()
	// A final MESSAGE rejection or cancellation may have removed this
	// session while the INVITE was being answered. Never revive it or
	// start another sender on a duplicate INVITE.
	if (s.broadcasts[deviceID] != bs && s.broadcasts[channelID] != bs) || bs.inviteReq != nil {
		s.mu.Unlock()
		socket.close()
		if bcCryptor != nil {
			bcCryptor.Zero()
		}
		return true
	}
	ctx, cancel := context.WithCancel(context.Background())
	bs.inviteReq = req
	bs.inviteResp = resp
	bs.cancel = cancel
	bs.secured = secured
	s.mu.Unlock()
	go func() {
		defer socket.close()
		if bcCryptor != nil {
			defer bcCryptor.Zero()
		}
		if !socket.connect(ctx) {
			if ctx.Err() == nil {
				fail("TCP 音频连接未建立")
				_ = s.sendVoiceBye(req, resp, true)
			}
			return
		}
		// Wake an in-flight TCP write immediately on BYE or safety stop.
		stopClose := context.AfterFunc(ctx, func() { _ = socket.conn.Close() })
		defer stopClose()
		close(bs.ready)
		runBroadcastSender(ctx, socket, uint32(ssrcNum), bs.audio, bs.writes, bcCryptor, bcSigner)
		if ctx.Err() == nil {
			fail("广播 RTP 发送中断")
			_ = s.sendVoiceBye(req, resp, true)
		}
	}()
	return true
}

// runBroadcastSender paces the platform→device audio: one source frame
// per 20 ms tick packetized as RTP/G.711 (8 kHz clock — the timestamp
// advances by the payload length). GB35114 sessions sign the plaintext
// frame (level B) into an RFC 8285 extension and encrypt the payload
// (level C). Twin of the device package's runTalkbackSender (gb28181-go#94).
func runBroadcastSender(ctx context.Context, socket *voiceSocket, ssrc uint32, frames <-chan []byte, writes <-chan broadcastWrite, cryptor platform.RTPCryptor, signer func(au []byte, ssrc, timestamp uint32) ([]byte, error)) {
	seq := uint16(randUint32())
	ts := randUint32()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			var frame []byte
			var write broadcastWrite
			select {
			case <-ctx.Done():
				return
			case write = <-writes:
				if write.ctx.Err() != nil {
					continue
				}
				frame = write.data
			case data, ok := <-frames:
				if !ok {
					return
				}
				frame = data
			}
			if len(frame) == 0 || len(frame) > 2048 {
				continue
			}
			if socket.offer.codec == "PCMU" {
				block := make([]byte, len(frame))
				for i, b := range frame {
					block[i] = broadcastMuLaw[b]
				}
				frame = block
			}
			// GB35114: sign the plaintext frame (level B) into an RFC
			// 8285 extension, then encrypt the payload (level C).
			var sigDER []byte
			if signer != nil {
				sig, err := signer(frame, ssrc, ts)
				if err != nil {
					slog.Debug("gb28181: broadcast AU signing failed", "error", err)
					return
				}
				sigDER = sig
			}
			payload := frame
			if cryptor != nil {
				payload = cryptor.Crypt(frame, ssrc, seq)
			}
			packet := &rtp.Packet{
				Header: rtp.Header{
					Version:        2,
					PayloadType:    socket.offer.pt,
					SequenceNumber: seq,
					Timestamp:      ts,
					SSRC:           ssrc,
				},
				Payload: payload,
			}
			if sigDER != nil {
				packet.Header.ExtensionProfile = rtp.ExtensionProfileTwoByte
				if err := packet.SetExtension(platform.RTPExtAUSignature, sigDER); err != nil {
					slog.Debug("gb28181: broadcast RTP extension failed", "error", err)
					return
				}
			}
			wire, err := packet.Marshal()
			if err != nil {
				slog.Debug("gb28181: broadcast RTP marshal failed", "error", err)
				return
			}
			if ctx.Err() != nil {
				return
			}
			if write.ctx != nil && write.ctx.Err() != nil {
				continue
			}
			if err := socket.send(wire); err != nil {
				slog.Debug("gb28181: broadcast send loop ended")
				return
			}
			seq++
			ts += uint32(len(frame))
			if write.sent != nil {
				close(write.sent)
			}
		}
	}
}

// isAudioOnlyOffer reports whether an SDP body is an audio-only offer
// (m=audio with no m=video anywhere) — the §9.12.1 broadcast INVITE form.
func isAudioOnlyOffer(sdp string) bool {
	hasAudio, hasVideo := false, false
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "m=video "):
			hasVideo = true
		case strings.HasPrefix(line, "m=audio "):
			hasAudio = true
		}
	}
	return hasAudio && !hasVideo
}

// randUint32 draws a random u32 from crypto/rand (session RTP
// identities must not be predictable across restarts).
func randUint32() uint32 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return uint32(time.Now().UnixNano())
	}
	return binary.BigEndian.Uint32(b[:])
}

// handleBroadcastAck processes the device's 语音广播应答 MESSAGE
// (A.2.6.11): informational for the armed session (the delivery hinges
// on the INVITE that follows), logged for observability.
func (s *Server) handleBroadcastAck(payload manscdp.BroadcastResponse) {
	slog.Info("gb28181: broadcast acknowledgement", "accepted", payload.Result == manscdp.BroadcastResultOK)
}
