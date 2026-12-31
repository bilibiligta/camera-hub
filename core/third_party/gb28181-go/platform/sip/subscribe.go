// GB/T 28181-2016 § 9.5 subscription engine: SUBSCRIBE Catalog/Alarm/
// MobilePosition with expiry refresh, SIP NOTIFY dispatch, and the alarm /
// mobile-position pipelines. Complements the periodic catalog poll
// (catalogLoop) with device-initiated pushes.

package sip

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/ghettovoice/gosip/sip"
	"github.com/mickeyzzc/gb28181-go/manscdp"
	"github.com/mickeyzzc/gb28181-go/platform"
)

// subscription refresh cadence: a subscription is renewed at 80% of its
// lifetime so a lost refresh still leaves a grace window before expiry.
const subscribeRefreshFraction = 80

// subCheckInterval is how often the refresh loop scans for due subscriptions.
const subCheckInterval = time.Second
const subRetryDelay = 30 * time.Second
const alarmAnswerTimeout = 10 * time.Second

// maxAlarmsPerDevice / maxPositionsPerDevice bound the in-memory rings
// exposed via the REST API (latest first).
const (
	maxAlarmsPerDevice    = 200
	maxPositionsPerDevice = 100
)

// gbSubscription tracks one active SUBSCRIBE (device + subject).
type gbSubscription struct {
	callID        string
	deviceID      string
	subject       manscdp.CmdType
	expires       time.Duration
	refreshAt     time.Time
	validUntil    time.Time
	lastRejection sip.StatusCode
	phase, detail string
	retired       chan struct{}
}

// subscriptionSubjects returns the configured subjects for a device.
func (s *Server) subscriptionSubjects() []manscdp.CmdType {
	var out []manscdp.CmdType
	if s.cfg.CatalogSubscriptionOn() {
		out = append(out, manscdp.CmdCatalog)
	}
	if s.cfg.AlarmSubscriptionOn() {
		out = append(out, manscdp.CmdAlarm)
	}
	if s.cfg.SubscribeMobilePosition {
		out = append(out, manscdp.CmdMobilePosition)
	}
	return out
}

// subscribeExpires resolves the configured subscription lifetime.
func (s *Server) subscribeExpires() time.Duration {
	if d, err := time.ParseDuration(s.cfg.SubscribeExpires); err == nil && d > 0 {
		return d
	}
	return time.Hour
}

// subscribeDevice (re)subscribes every configured subject for a device.
// Called on REGISTER (and re-REGISTER) — the refresh loop keeps them alive.
func (s *Server) subscribeDevice(deviceID string) {
	for _, subject := range s.subscriptionSubjects() {
		if err := s.sendSubscribe(deviceID, subject, nil); err != nil {
			slog.Debug("gb28181: subscribe failed", "subject", subject)
		}
	}
}

// Every REGISTER and refresh owns a distinct transaction. Reserve the new
// generation before sending, and discard refresh work queued before a reconnect.
func (s *Server) sendSubscribe(deviceID string, subject manscdp.CmdType, previous *gbSubscription) error {
	dev, ok := s.deviceMgr.Device(deviceID)
	if !ok || dev.Status.Load() != platform.DeviceOnline {
		return platform.ErrDeviceOffline
	}
	dev.Mu.RLock()
	netAddr := dev.NetAddr
	dev.Mu.RUnlock()

	expires := s.subscribeExpires()
	sub := &gbSubscription{deviceID: deviceID, subject: subject, expires: expires, retired: make(chan struct{}), phase: "connecting", detail: "等待告警订阅应答"}
	key := deviceID + "|" + string(subject)
	s.subMu.Lock()
	old := s.subscriptions[key]
	current, registered := s.deviceMgr.Device(deviceID)
	if (previous != nil && old != previous) || !registered || current != dev || dev.Status.Load() != platform.DeviceOnline {
		s.subMu.Unlock()
		return nil
	}
	if old != nil {
		close(old.retired)
		// Keep only the last final status, never the device reason phrase
		// or a concatenation of previous retries. OFF starts a clean epoch.
		sub.lastRejection = old.lastRejection
		if old.phase == "subscribed" || old.phase == "connecting" {
			sub.validUntil = old.validUntil
		}
		if !sub.validUntil.IsZero() {
			sub.detail = "等待告警续订应答"
		}
	}
	s.subscriptions[key] = sub
	s.subMu.Unlock()
	// The SIP method is SUBSCRIBE, but MANSCDP uses a Query body.
	// Interval belongs to MobilePosition only. For alarms follow the
	// presence event package used by WVP's alarmSubscribe.
	query := manscdp.Subscribe{CmdType: subject, SN: int(time.Now().UnixNano()%999999) + 1, DeviceID: deviceID}
	event := string(subject)
	switch subject {
	case manscdp.CmdMobilePosition:
		query.Interval = 5
	case manscdp.CmdAlarm:
		// WVP 2f25c2de SIPRequestHeaderProvider.createSubscribeRequest:
		// each new dialogue has a numeric presence id. Use the same SN
		// on retransmission without creating a second subscription.
		event = "presence;id=" + strconv.Itoa(query.SN%10000)
	}
	body, err := manscdp.Encode(query)
	if err != nil {
		s.finishSubscription(sub, nil, "告警订阅请求生成失败")
		return err
	}

	serverHost := s.localIPFor(netAddr)
	eventHdr := &sip.GenericHeader{HeaderName: "Event", Contents: event}
	expHdr := sip.Expires(int(expires.Seconds()))
	tx, err := s.sendSubscriptionRequest(sub, netAddr, serverHost,
		eventHdr, &expHdr, "Application/MANSCDP+xml", string(body))
	if err != nil {
		s.finishSubscription(sub, nil, "告警订阅发送失败")
		return err
	}
	if subject == manscdp.CmdAlarm {
		go s.awaitAlarmAnswer(sub, tx.Responses())
	} else {
		s.subMu.Lock()
		sub.refreshAt = time.Now().Add(expires * subscribeRefreshFraction / 100)
		s.subMu.Unlock()
	}
	return nil
}

func (s *Server) awaitAlarmAnswer(sub *gbSubscription, responses <-chan sip.Response) {
	timeout := time.NewTimer(alarmAnswerTimeout)
	defer timeout.Stop()
	for {
		select {
		case <-sub.retired:
			return
		case <-timeout.C:
			s.finishSubscription(sub, nil, "告警订阅应答超时")
			return
		case resp, ok := <-responses:
			if !ok {
				s.finishSubscription(sub, nil, "告警订阅未收到最终应答")
				return
			}
			if resp.IsProvisional() {
				continue
			}
			s.finishSubscription(sub, resp, "")
			return
		}
	}
}

func (s *Server) finishSubscription(sub *gbSubscription, resp sip.Response, detail string) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	if s.subscriptions[sub.deviceID+"|"+string(sub.subject)] != sub || sub.phase != "connecting" {
		return
	}
	now := time.Now()
	sub.phase, sub.detail, sub.refreshAt = "retrying", detail, now.Add(subRetryDelay)
	sub.lastRejection = 0
	if resp == nil {
		return
	}
	code := resp.StatusCode()
	if !resp.IsSuccess() {
		sub.lastRejection = code
		sub.detail = fmt.Sprintf("设备拒绝告警订阅（SIP %d）", code)
		// Report header presence only. Never include the peer's reason,
		// challenge parameters, expiry value or response body in diagnostics.
		challenge := len(resp.GetHeaders("WWW-Authenticate")) != 0 || len(resp.GetHeaders("Proxy-Authenticate")) != 0
		minExpires := len(resp.GetHeaders("Min-Expires")) != 0
		if challenge {
			sub.detail += "，应答含认证挑战"
		}
		if minExpires {
			sub.detail += "，应答含最短订阅期限"
		}
		// RFC 3261 §21.4.4: don't repeat an unchanged forbidden request.
		// Keep the subject so REGISTER or OFF -> OK can start a new one.
		if sub.subject == manscdp.CmdAlarm && code == 403 && !challenge && !minExpires {
			sub.refreshAt = time.Time{}
			sub.detail += "，设备重新注册或离线恢复后再试"
		}
		return
	}
	if h := resp.GetHeaders("Expires"); len(h) > 0 {
		seconds, err := strconv.ParseUint(strings.TrimSpace(h[0].Value()), 10, 32)
		if err != nil || seconds == 0 {
			sub.detail = fmt.Sprintf("告警订阅有效期无效（SIP %d）", code)
			return
		}
		sub.expires = min(sub.expires, time.Duration(seconds)*time.Second)
	}
	sub.validUntil = now.Add(sub.expires)
	sub.refreshAt = now.Add(sub.expires / 100 * subscribeRefreshFraction)
	sub.phase, sub.detail = "subscribed", fmt.Sprintf("设备已接受告警订阅（SIP %d）", code)
}

func (s *Server) AlarmSubscription(deviceID string) (string, string) {
	if !s.cfg.AlarmSubscriptionOn() {
		return "idle", "告警订阅未启用"
	}
	s.subMu.Lock()
	defer s.subMu.Unlock()
	sub := s.subscriptions[deviceID+"|"+string(manscdp.CmdAlarm)]
	if sub == nil {
		return "idle", "尚未发起告警订阅"
	}
	if sub.phase == "connecting" {
		if sub.lastRejection != 0 {
			return sub.phase, fmt.Sprintf("%s，上次被拒绝（SIP %d）", sub.detail, sub.lastRejection)
		}
		if !sub.validUntil.IsZero() && !time.Now().Before(sub.validUntil) {
			return sub.phase, "告警订阅已到期，等待告警续订应答"
		}
	}
	if sub.phase == "subscribed" && !time.Now().Before(sub.validUntil) {
		return "retrying", "告警订阅已到期"
	}
	return sub.phase, sub.detail
}

// subscribeLoop renews subscriptions before they expire until ctx cancels.
func (s *Server) subscribeLoop(ctx context.Context) {
	ticker := time.NewTicker(subCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now()
			s.subMu.Lock()
			var due []*gbSubscription
			for _, sub := range s.subscriptions {
				if !sub.refreshAt.IsZero() && !now.Before(sub.refreshAt) {
					due = append(due, sub)
				}
			}
			s.subMu.Unlock()
			for _, sub := range due {
				dev, ok := s.deviceMgr.Device(sub.deviceID)
				if !ok || dev.Status.Load() != platform.DeviceOnline { // offline: re-REGISTER resubscribes
					continue
				}
				if err := s.sendSubscribe(sub.deviceID, sub.subject, sub); err != nil {
					slog.Debug("gb28181: subscription refresh failed", "subject", sub.subject)
				}
			}
		}
	}
}

// SuspendSubscriptions retires outstanding transactions on heartbeat loss.
// A device may come back via Keepalive without issuing another REGISTER.
func (s *Server) SuspendSubscriptions(deviceID string) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for key, sub := range s.subscriptions {
		if sub.deviceID != deviceID {
			continue
		}
		close(sub.retired)
		s.subscriptions[key] = &gbSubscription{
			deviceID: deviceID, subject: sub.subject, phase: "idle", detail: "设备离线",
			refreshAt: time.Now(), retired: make(chan struct{}),
		}
	}
}

// DropSubscriptions removes pending work on server shutdown.
func (s *Server) DropSubscriptions(deviceID string) { s.unsubscribeDevice(deviceID) }

// unsubscribeDevice drops a device's subscriptions (unregister / teardown).
func (s *Server) unsubscribeDevice(deviceID string) {
	s.subMu.Lock()
	for key, sub := range s.subscriptions {
		if sub.deviceID == deviceID {
			close(sub.retired)
			delete(s.subscriptions, key)
		}
	}
	s.subMu.Unlock()
}

// handleNotify processes a SIP NOTIFY from a device: catalog-change, alarm,
// or mobile-position reports (GB/T 28181-2016 § 9.5).
func (s *Server) handleNotify(req sip.Request, tx sip.ServerTransaction) {
	terminated := s.endAlarmSubscription(req)
	body := req.Body()
	if body == "" {
		if terminated {
			s.respond(req, tx, statusOK, "OK", nil)
			return
		}
		s.respond(req, tx, statusBadRequest, "Empty body", nil)
		return
	}
	ct, payload, err := manscdp.Decode([]byte(body))
	if err != nil {
		s.respond(req, tx, statusBadRequest, "Invalid MANSCDP body", nil)
		return
	}

	// Process BEFORE responding: a caller treating the 200 as "handled"
	// (tests asserting merged channels, alarm rings) must observe the
	// effects already applied.
	switch p := payload.(type) {
	case manscdp.CatalogNotify:
		slog.Info("gb28181: catalog change notified", "device", p.DeviceID, "channels", len(p.Item))
		s.mergeCatalogChannels(p.DeviceID, p.Item, p.SumNum)
	case manscdp.Alarm:
		s.handleAlarm(req, p)
	case manscdp.MobilePosition:
		s.handleMobilePosition(p)
	case manscdp.Subscribe, manscdp.CatalogQuery, manscdp.Catalog, manscdp.RecordInfoQuery:
		s.respond(req, tx, statusBadRequest, "Unexpected MANSCDP body", nil)
		return
	default:
		slog.Debug("gb28181: unhandled NOTIFY CmdType", "cmdtype", ct)
	}

	s.respond(req, tx, statusOK, "OK", nil)
}

// handleAlarm ingests one alarm notification: resolve the camera, publish to
// the event bus (SSE / notifications), and keep a ring for the REST API.
func (s *Server) handleAlarm(req sip.Request, a manscdp.Alarm) {
	receivedAt := time.Now()
	// The alarm body's DeviceID is the alarming channel (GB/T 28181-2016
	// § 9.5.2); group rings and camera lookup by the OWNING device.
	ownerID := s.deviceOfChannel(a.DeviceID)
	if ownerID == "" {
		ownerID = a.DeviceID
	}
	cameraID := ""
	if enrol := s.enroller(); enrol != nil {
		if id, ok := enrol.GB28181CameraIDByChannel(ownerID, a.DeviceID); ok {
			cameraID = id
		}
	}
	evt := GB28181AlarmEvent{
		CameraID:         cameraID,
		DeviceID:         a.DeviceID,
		ChannelID:        a.DeviceID,
		AlarmPriority:    a.AlarmPriority,
		AlarmMethod:      a.AlarmMethod,
		VideoAlarmType:   a.VideoAlarmType(),
		AlarmType:        a.AlarmType,
		AlarmTime:        a.AlarmTime,
		AlarmDescription: a.AlarmDescription,
		ReceivedAt:       receivedAt,
		Stale:            s.staleAlarm(req, ownerID, a.AlarmTime, receivedAt),
	}
	if evt.AlarmType == "" && len(a.Info) == 1 && len(a.Info[0].Types) == 1 {
		evt.AlarmType = a.Info[0].Types[0]
	}
	slog.Info("gb28181: alarm received", "device", a.DeviceID, "camera", cameraID,
		"priority", a.AlarmPriority, "method", a.AlarmMethod, "type", a.AlarmType)

	s.subMu.Lock()
	s.alarmRing[ownerID] = append([]GB28181AlarmEvent{evt}, s.alarmRing[ownerID]...)
	if len(s.alarmRing[ownerID]) > maxAlarmsPerDevice {
		s.alarmRing[ownerID] = s.alarmRing[ownerID][:maxAlarmsPerDevice]
	}
	s.subMu.Unlock()

	if bus := s.eventBusSnapshot(); bus != nil {
		bus.Publish(context.Background(), TopicGB28181Alarm, evt)
	}

	// Alarm-triggered streaming (#355): INVITE the alarming channel when it
	// is not already streaming (recording-owned sessions are left alone).
	s.alarmLinkage.Trigger(ownerID, a.DeviceID, s.cfg.AlarmLinkage)
}

// GB28181Alarms returns the device's most recent alarms (latest first).
func (s *Server) GB28181Alarms(deviceID string) []GB28181AlarmEvent {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	out := make([]GB28181AlarmEvent, len(s.alarmRing[deviceID]))
	copy(out, s.alarmRing[deviceID])
	return out
}

// handleMobilePosition stores one position report in the per-device ring.
func (s *Server) handleMobilePosition(p manscdp.MobilePosition) {
	pos := platform.GBPosition{
		DeviceID:  p.DeviceID,
		Time:      p.Time,
		Longitude: p.Longitude,
		Latitude:  p.Latitude,
		Speed:     p.Speed,
		Direction: p.Direction,
		Altitude:  p.Altitude,
		UpdatedAt: time.Now(),
	}
	s.subMu.Lock()
	s.posRing[p.DeviceID] = append([]platform.GBPosition{pos}, s.posRing[p.DeviceID]...)
	if len(s.posRing[p.DeviceID]) > maxPositionsPerDevice {
		s.posRing[p.DeviceID] = s.posRing[p.DeviceID][:maxPositionsPerDevice]
	}
	s.subMu.Unlock()
	slog.Debug("gb28181: mobile position received", "device", p.DeviceID,
		"lon", p.Longitude, "lat", p.Latitude, "speed", p.Speed)
}

// GB28181Positions returns the device's most recent positions (latest first).
func (s *Server) GB28181Positions(deviceID string) []platform.GBPosition {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	out := make([]platform.GBPosition, len(s.posRing[deviceID]))
	copy(out, s.posRing[deviceID])
	return out
}

// Only use a ten-digit GB domain in the identity URI. Arbitrary Digest
// realms are not hostnames. Via and Contact always retain the local route.
func subscriptionFromHost(subject manscdp.CmdType, realm, host string) string {
	if subject == manscdp.CmdAlarm && len(realm) == 10 && strings.Trim(realm, "0123456789") == "" {
		return realm
	}
	return host
}

func (s *Server) sendSubscriptionRequest(sub *gbSubscription, netAddr, serverHost string, eventHdr sip.Header, expiresHdr sip.Header, contentType, body string) (sip.ClientTransaction, error) {
	deviceID := sub.deviceID
	s.mu.Lock()
	srv := s.gosipSrv
	s.mu.Unlock()
	if srv == nil {
		return nil, fmt.Errorf("gb28181: SIP server not started")
	}

	devHost, devPortStr, err := net.SplitHostPort(netAddr)
	if err != nil {
		return nil, fmt.Errorf("gb28181: invalid device address")
	}
	devPort, err := strconv.Atoi(devPortStr)
	if err != nil {
		return nil, fmt.Errorf("gb28181: invalid device port")
	}
	portVal := sip.Port(devPort)

	from := s.newTaggedFrom(subscriptionFromHost(sub.subject, s.cfg.Realm, serverHost))
	to := &sip.Address{
		DisplayName: sip.String{Str: deviceID},
		Uri:         &sip.SipUri{FUser: sip.String{Str: deviceID}, FHost: devHost, FPort: &portVal},
	}
	recipient := &sip.SipUri{FUser: sip.String{Str: deviceID}, FHost: devHost, FPort: &portVal, FUriParams: s.deviceTransportParams(deviceID)}

	req, err := s.buildRequest(sip.SUBSCRIBE, serverHost, from, to, recipient, "", contentType, body)
	if err != nil {
		return nil, err
	}
	if eventHdr != nil {
		req.AppendHeader(eventHdr)
	}
	if expiresHdr != nil {
		req.AppendHeader(expiresHdr)
	}
	// NOTIFY can arrive even before the SUBSCRIBE response.
	if id, ok := req.CallID(); ok {
		s.subMu.Lock()
		sub.callID = id.String()
		s.subMu.Unlock()
	}
	return s.trackedRequest(srv.Request, req)
}
