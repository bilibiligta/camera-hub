package protocol

import (
	"context"
	"strconv"
	"strings"
	"time"

	"camera-hub/internal/model"
)

const (
	createPullPoint     = eventsNS + "/EventPortType/CreatePullPointSubscriptionRequest"
	pullMessages        = eventsNS + "/PullPointSubscription/PullMessagesRequest"
	subscriptionManager = "http://docs.oasis-open.org/wsn/bw-2/SubscriptionManager/"
	// 客户端请求超时为 10 秒，留出网络传输的余量。
	pullBody = `<tev:PullMessages><tev:Timeout>PT5S</tev:Timeout><tev:MessageLimit>50</tev:MessageLimit></tev:PullMessages>`
)

type onvifNotification struct {
	Topic   string
	Message struct {
		Timestamp string `xml:"UtcTime,attr"`
		Operation string `xml:"PropertyOperation,attr"`
		Source    []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:"Value,attr"`
		} `xml:"Source>SimpleItem"`
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:"Value,attr"`
		} `xml:"Data>SimpleItem"`
	} `xml:"Message>Message"`
}

// Events 在算法启动时建立 PullPoint，设备重启或租约失效后自动重新订阅。
func (a *ONVIFAdapter) Events(ctx context.Context) (<-chan model.Event, error) {
	if a.endpoint == nil || a.http == nil {
		return nil, model.ErrUnsupported
	}
	attempt := a.begin()
	channel := make(chan model.Event, 16)
	go func() {
		defer close(channel)
		defer attempt.phase.Store(stopped)
		delay := time.Second
		for ctx.Err() == nil {
			if a.runSubscription(ctx, channel, attempt) {
				delay = time.Second
			}
			attempt.phase.Store(retrying)
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
				delay = min(2*delay, time.Minute)
			}
		}
	}()
	return channel, nil
}

// runSubscription 返回当前订阅是否至少成功拉取过一次消息。
func (a *ONVIFAdapter) runSubscription(ctx context.Context, out chan<- model.Event, attempt *subscriptionAttempt) bool {
	services, err := a.resolveServices(ctx)
	if err != nil {
		return false
	}
	if !attempt.queried.Load() && a.discoverEventTopics(ctx, services.events, attempt) {
		// 只有成功返回或设备明确不支持时才停止查询。临时网络错误应在重连后重试。
		attempt.queried.Store(true)
	}
	subscription, err := a.soap(ctx, services.events, createPullPoint,
		`<tev:CreatePullPointSubscription><tev:InitialTerminationTime>PT60S</tev:InitialTerminationTime></tev:CreatePullPointSubscription>`)
	if err != nil {
		return false
	}
	manager, err := a.deviceURL(subscription.Reference, false)
	if err != nil {
		return false
	}
	endpoint := manager.String()
	params := subscription.Parameters.Items
	defer func() {
		// 主上下文取消后仍尽量释放摄像头上的有限订阅名额。
		releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = a.soap(releaseCtx, endpoint, subscriptionManager+"UnsubscribeRequest", `<wsnt:Unsubscribe/>`, params...)
	}()

	renewAt := nextRenewal(subscription)
	pulled := false
	for ctx.Err() == nil {
		if !time.Now().Before(renewAt) {
			result, err := a.soap(ctx, endpoint, subscriptionManager+"RenewRequest",
				`<wsnt:Renew><wsnt:TerminationTime>PT60S</wsnt:TerminationTime></wsnt:Renew>`, params...)
			if err != nil {
				return pulled
			}
			renewAt = nextRenewal(result)
		}
		started := time.Now()
		response, err := a.soap(ctx, endpoint, pullMessages, pullBody, params...)
		if err != nil {
			return pulled
		}
		pulled = true
		attempt.phase.Store(subscribed)
		// 部分设备只在 PullMessages 中返回实际租期。
		if response.TerminationTime != "" {
			if next := nextRenewal(response); next.Before(renewAt) {
				renewAt = next
			}
		}
		for _, notification := range response.Notifications {
			event, ok := notification.event(a.device.ID)
			if !ok {
				continue
			}
			select {
			case <-ctx.Done():
				return pulled
			case out <- event:
			default: // 避免通道积压阻塞续租。
			}
		}
		// 固件若提前返回空结果，不可在局域网内高速轮询。
		if wait := 250*time.Millisecond - time.Since(started); wait > 0 {
			select {
			case <-ctx.Done():
				return pulled
			case <-time.After(wait):
			}
		}
	}
	return pulled
}

// 使用设备报告的时间差，避免设备时钟偏移影响租约。
func nextRenewal(response *onvifResponse) time.Time {
	now := time.Now()
	expiry := strings.TrimSpace(response.TerminationTime)
	ttl := time.Minute
	if end, err := time.Parse(time.RFC3339, expiry); err == nil {
		current, err := time.Parse(time.RFC3339, strings.TrimSpace(response.CurrentTime))
		if err != nil {
			current = now
		}
		ttl = end.Sub(current)
	} else if strings.HasPrefix(expiry, "PT") {
		if d, err := time.ParseDuration(strings.ToLower(expiry[2:])); err == nil {
			ttl = d
		}
	}
	return now.Add(max(250*time.Millisecond, min(ttl/2, 40*time.Second)))
}

// 初始化、删除和解除状态都不是新告警。只接受来自 Data 的状态，忽略 Source 中的设备标识。
func (n onvifNotification) event(id string) (model.Event, bool) {
	kind := mapONVIFTopic(n.Topic)
	if kind == "" {
		return model.Event{}, false
	}
	switch strings.ToLower(strings.TrimSpace(n.Message.Operation)) {
	case "initialized", "deleted":
		return model.Event{}, false
	}
	// 部分设备把人员/徘徊/声音/越线结果作为通用 Motion 主题的 Data 字段。
	// 仅对明确阳性字段细化已经识别的主题，避免把未知主题误升级为告警。
	var specificKind model.EventType
	for _, item := range n.Message.Data {
		name := strings.ToLower(strings.TrimSpace(item.Name))
		active := false
		switch strings.ToLower(strings.TrimSpace(item.Value)) {
		case "true", "1", "active", "on", "yes", "detected":
			active = true
		}
		switch name {
		case "ismotion", "state", "ismotiondetected", "isactive", "active", "alarm", "logicalstate",
			"isinside", "isdetected", "detected", "ishuman", "issounddetected", "isloitering", "islinecrossed":
			switch strings.ToLower(strings.TrimSpace(item.Value)) {
			case "false", "0", "inactive", "off", "no", "cleared", "idle":
				return model.Event{}, false
			}
		}
		if !active || specificKind != "" {
			continue
		}
		switch name {
		case "ishuman":
			specificKind = model.EventHuman
		case "isloitering":
			specificKind = model.EventLoiter
		case "issounddetected":
			specificKind = model.EventSound
		case "islinecrossed":
			specificKind = model.EventLineCross
		}
	}
	if specificKind != "" {
		kind = specificKind
	}
	when, err := time.Parse(time.RFC3339, strings.TrimSpace(n.Message.Timestamp))
	if err != nil {
		when = time.Now()
	}
	event := model.Event{DeviceID: id, Type: kind, Timestamp: when}
	// 只传递明确的数值通道号，忽略设备序列号、厂商令牌和原始 XML。
	for _, item := range n.Message.Source {
		switch strings.ToLower(strings.TrimSpace(item.Name)) {
		case "channel", "channelid", "channelnumber", "videochannel":
			if ch, err := strconv.ParseUint(strings.TrimSpace(item.Value), 10, 16); err == nil {
				event.Data = map[string]any{"channel": int(ch)}
				return event, true
			}
		}
	}
	return event, true
}

func mapONVIFTopic(topic string) model.EventType {
	value := strings.ToLower(topic)
	switch {
	case strings.Contains(value, "human"), strings.Contains(value, "person"):
		return model.EventHuman
	case strings.Contains(value, "intrusion"):
		return model.EventAreaIntrusion
	case strings.Contains(value, "motion"):
		return model.EventMotion
	case strings.Contains(value, "detectedsound"), strings.Contains(value, "sounddetector"),
		strings.Contains(value, "soundalarm"), strings.Contains(value, "audiodetection"), strings.Contains(value, "audiosource"):
		return model.EventSound
	case strings.Contains(value, "loiter"):
		return model.EventLoiter
	case strings.Contains(value, "fielddetector"), strings.Contains(value, "area"):
		return model.EventAreaIntrusion
	case strings.Contains(value, "linedetector"), strings.Contains(value, "linecross"):
		return model.EventLineCross
	default:
		return ""
	}
}
