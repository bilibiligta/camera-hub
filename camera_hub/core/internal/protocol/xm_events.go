package protocol

import (
	"context"
	"strings"
	"time"

	"camera-hub/internal/model"
)

// Events 只订阅设备的现有告警，不更改侦测、布防或云台配置。
func (a *XMAdapter) Events(ctx context.Context) (<-chan model.Event, error) {
	attempt := a.begin()
	finish := func() {
		if ctx.Err() != nil || a.life.Err() != nil {
			attempt.phase.Store(stopped)
		} else {
			attempt.phase.Store(retrying)
		}
	}
	s, err := a.connect(ctx)
	if err != nil {
		finish()
		return nil, err
	}
	stopRequest := context.AfterFunc(ctx, func() { s.Close() })
	stopAdapter := context.AfterFunc(a.life, func() { s.Close() })
	cleanup := func() {
		stopAdapter()
		stopRequest()
		s.Close()
	}
	if _, err = s.request(ctx, xmAlarmSubscribe, s.command("", nil)); err != nil {
		cleanup()
		finish()
		return nil, err
	}
	attempt.phase.Store(subscribed)
	events := make(chan model.Event, 16)
	go func() {
		defer close(events)
		defer finish()
		defer cleanup()
		ticker := time.NewTicker(s.heartbeat)
		defer ticker.Stop()
		done := make(chan struct{})
		defer close(done)
		go func() {
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					if err := s.sendJSON(ctx, xmKeepAlive, s.command("KeepAlive", nil)); err != nil {
						s.Close()
						return
					}
				}
			}
		}()
		for {
			cmd, reply, err := s.read(time.Now().Add(3*s.heartbeat + time.Second))
			if err != nil {
				return
			}
			if cmd == xmKeepAlive+1 && reply.Ret != 100 {
				return
			}
			if cmd != xmAlarmPush {
				continue
			}
			e, ok := a.alarmEvent(reply)
			if !ok {
				continue
			}
			select {
			case events <- e:
			case <-ctx.Done():
				return
			case <-a.life.Done():
				return
			default: // 订阅者过慢时不阻塞设备连接。
			}
		}
	}()
	return events, nil
}

func (a *XMAdapter) alarmEvent(reply xmReply) (model.Event, bool) {
	info := reply.AlarmInfo
	if !strings.EqualFold(info.Status, "Start") {
		return model.Event{}, false
	}
	if info.Channel != "" {
		ch, err := info.Channel.Int64()
		if err != nil || ch != int64(a.channel) {
			return model.Event{}, false
		}
	} else if a.channel != 0 {
		return model.Event{}, false
	}
	var kind model.EventType
	switch strings.ToLower(info.Event) {
	case "videomotion", "motiondetect", "motion":
		kind = model.EventMotion
	case "videoblind", "videoblinddetect", "blinddetect":
		kind = model.EventVideoTamper
	case "humandetect", "human", "humanalarm", "persondetect", "pedestriandetect":
		kind = model.EventHuman
	case "audiomutation", "audioloud", "sounddetect", "audiodetect":
		kind = model.EventSound
	case "crossline", "linecross":
		kind = model.EventLineCross
	case "areaalarm", "regionintrusion", "areaintrusion":
		kind = model.EventAreaIntrusion
	default:
		return model.Event{}, false
	}
	return model.Event{DeviceID: a.device.ID, Timestamp: time.Now(), Type: kind, Data: map[string]any{"source": "xm", "channel": a.channel}}, true
}
