package protocol

import (
	"context"
	"errors"
	"net/url"
	"slices"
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
	// 一次 PullMessages 最多请求 50 条通知，每条可同时上报 6 个独立分类。
	// 允许下游在整批解析结束后再调度，同时保持队列有界、续租不阻塞。
	channel := make(chan model.Event, 50*6)
	go func() {
		defer close(channel)
		defer attempt.phase.Store(stopped)
		delay := time.Second
		for ctx.Err() == nil {
			if a.runSubscription(ctx, channel, attempt) {
				delay = time.Second
			}
			attempt.epoch.Add(1)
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
	failed := func(stage string, err error) {
		switch {
		case errors.Is(err, model.ErrInvalidCredentials):
			stage += "，请检查 ONVIF 账号与权限"
		case errors.Is(err, model.ErrUnsupported):
			stage += "，设备未提供此服务"
		}
		attempt.failure.Store(&stage)
	}
	services, err := a.resolveServices(ctx)
	if err != nil {
		failed("无法查询设备能力", err)
		return false
	}
	if !attempt.queried.Load() && a.discoverEventTopics(ctx, services.events, attempt) {
		// 只有成功返回或设备明确不支持时才停止查询。临时网络错误应在重连后重试。
		attempt.queried.Store(true)
	}
	subscription, err := a.soap(ctx, services.events, createPullPoint,
		`<tev:CreatePullPointSubscription><tev:InitialTerminationTime>PT60S</tev:InitialTerminationTime></tev:CreatePullPointSubscription>`)
	if err != nil {
		failed("创建事件订阅失败", err)
		return false
	}
	// 相对引用以已校验的事件服务为基准，它的端口和目录可能与设备服务不同。
	eventService, err := url.Parse(services.events)
	if err != nil {
		failed("事件服务地址无效", err)
		return false
	}
	manager, err := resolveONVIFURL(eventService, subscription.Reference, false)
	if err != nil {
		failed("订阅回执地址无效", err)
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
				failed("事件续订失败", err)
				return pulled
			}
			renewAt = nextRenewal(result)
		}
		started := time.Now()
		body := pullBody
		// 短租约或临近续订时，空闲设备也必须在续订时间前结束长轮询。
		if remaining := renewAt.Sub(started); remaining < 5*time.Second {
			seconds := max(time.Millisecond, remaining.Truncate(time.Millisecond)).Seconds()
			body = strings.Replace(pullBody, "PT5S", "PT"+strconv.FormatFloat(seconds, 'f', -1, 64)+"S", 1)
		}
		response, err := a.soap(ctx, endpoint, pullMessages, body, params...)
		if err != nil {
			failed("拉取设备事件失败", err)
			return pulled
		}
		pulled = true
		attempt.failure.Store(nil)
		attempt.phase.Store(subscribed)
		// 部分设备只在 PullMessages 中返回实际租期。
		if response.TerminationTime != "" {
			if next := nextRenewal(response); next.Before(renewAt) {
				renewAt = next
			}
		}
		for _, notification := range response.Notifications {
			for _, event := range notification.events(a.device.ID) {
				// 队列内的旧通知可能在重连后才被消费。仅供调度器判断本次订阅的能力。
				if event.Data == nil {
					event.Data = make(map[string]any, 1)
				}
				event.Data["subscription_epoch"] = attempt.epoch.Load()
				select {
				case <-ctx.Done():
					return pulled
				case out <- event:
				default: // 避免通道积压阻塞续租。
				}
			}
		}
		// 固件若提前返回空结果，不可在局域网内高速轮询。
		if wait := min(250*time.Millisecond-time.Since(started), time.Until(renewAt)); wait > 0 {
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
func (n onvifNotification) events(id string) []model.Event {
	kind := mapONVIFTopic(n.Topic)
	// TP 的汇总主题本身不能证明哪类告警生效，只接受已知的阳性分类字段。
	topic := strings.ToLower(strings.TrimSpace(n.Topic))
	smart := strings.HasSuffix(topic, "/cellmotiondetector/tpsmartevent") ||
		strings.HasSuffix(topic, "/tpsmarteventdetector/tpsmartevent")
	if kind == "" && !smart {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(n.Message.Operation)) {
	case "initialized", "deleted":
		return nil
	}
	// 部分设备把人员/徘徊/声音/越线结果作为通用 Motion 主题的 Data 字段。
	// 仅对明确阳性字段细化已经识别的主题，避免把未知主题误升级为告警。
	// 同一通知可同时触发多个分类。按首次出现顺序去重，解除仅取消对应分类。
	var activeBuf, clearedBuf [6]model.EventType
	active, cleared := activeBuf[:0], clearedBuf[:0]
	for _, item := range n.Message.Data {
		name := strings.ToLower(strings.TrimSpace(item.Name))
		var category model.EventType
		switch name {
		case "ismotion", "ismotiondetected":
			category = model.EventMotion
		case "ishuman", "ispeople":
			category = model.EventHuman
		case "isintrusion":
			category = model.EventAreaIntrusion
		case "isloitering":
			category = model.EventLoiter
		case "issounddetected":
			category = model.EventSound
		case "islinecrossed", "islinecross":
			category = model.EventLineCross
		case "state", "isactive", "active", "alarm", "logicalstate",
			"isinside", "isdetected", "detected", "isvideoblind", "iscovered", "ismasked", "isblocked", "istampered":
		default:
			continue
		}
		switch strings.ToLower(strings.TrimSpace(item.Value)) {
		case "true", "1", "active", "on", "yes", "detected":
			if category != "" && !slices.Contains(active, category) {
				active = append(active, category)
			}
		case "false", "0", "inactive", "off", "no", "cleared", "idle":
			// 通用状态和移动主题自身的解除对整条通知生效。
			if category == "" || (kind == model.EventMotion && category == model.EventMotion) {
				return nil
			}
			if !slices.Contains(cleared, category) {
				cleared = append(cleared, category)
			}
		}
	}
	if len(active) == 0 && len(cleared) == 0 && !smart {
		active = append(active, kind)
	}
	active = slices.DeleteFunc(active, func(k model.EventType) bool { return slices.Contains(cleared, k) })
	if len(active) == 0 {
		return nil
	}
	when, err := time.Parse(time.RFC3339, strings.TrimSpace(n.Message.Timestamp))
	if err != nil {
		when = time.Now()
	}
	events := make([]model.Event, len(active))
	for i, category := range active {
		events[i] = model.Event{DeviceID: id, Type: category, Timestamp: when}
	}
	// 只传递明确的数值通道号，忽略设备序列号、厂商令牌和原始 XML。
	for _, item := range n.Message.Source {
		switch strings.ToLower(strings.TrimSpace(item.Name)) {
		case "channel", "channelid", "channelnumber", "videochannel":
			if ch, err := strconv.ParseUint(strings.TrimSpace(item.Value), 10, 16); err == nil {
				for i := range events {
					events[i].Data = map[string]any{"channel": int(ch)}
				}
				return events
			}
		}
	}
	return events
}

func mapONVIFTopic(topic string) model.EventType {
	value := strings.ToLower(strings.TrimSpace(topic))
	// CellMotionDetector 也是厂商放置人形、越线等主题的容器，其名字不能代表子主题。
	if _, child, ok := strings.Cut(value, "cellmotiondetector/"); ok {
		value = child
	}
	// 只认明确的镜头遮挡主题。隐私遮罩配置、失焦、面部遮挡属于不同语义。
	leaf := value[strings.LastIndexAny(value, "/:")+1:]
	switch leaf {
	case "people", "peopledetect":
		return model.EventHuman
	case "videoblind", "videoblinddetect", "videomask", "lenscovered", "videocover", "lensblocked":
		return model.EventVideoTamper
	}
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
