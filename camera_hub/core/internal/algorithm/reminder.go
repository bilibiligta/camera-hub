package algorithm

import (
	"context"
	"fmt"
	"sync"
	"time"

	"camera-hub/internal/model"
)

// 本文件落实 SEC-BABY-01 / BABY-02 / BABY-03：
// baby_cry 等事件只生成提醒，文案必须提示"请人工查看确认"，且明确非安全保证、不可无人值守依赖。
// 本文件不 import control 的执行器类型，也不持有 protocol.Adapter，结构上无法驱动执行器。

// Reminder 是一条提醒。它只面向人，不含任何执行器命令。
type Reminder struct {
	DeviceID  string          `json:"device_id"`
	Type      model.EventType `json:"type"`
	Text      string          `json:"text"`
	Timestamp time.Time       `json:"timestamp"`
}

// ReminderSink 是提醒输出接口（可由 Web UI 推送、MQTT 或本地日志实现）。
type ReminderSink interface {
	Notify(ctx context.Context, reminder Reminder) error
}

// BabyCryReminderText 返回婴儿哭声提醒文案，禁止确定性措辞。
func BabyCryReminderText() string {
	return "检测到疑似婴儿哭声，请人工查看确认。本提醒仅为辅助提示，非安全保证，不可无人值守依赖。"
}

// EventRouter 把事件转换为提醒，并做限流。它没有任何执行器调用路径。
type EventRouter struct {
	sink ReminderSink

	mu     sync.Mutex
	lastAt map[model.EventKey]time.Time
}

// NewEventRouter 构造事件路由器。
func NewEventRouter(sink ReminderSink) *EventRouter {
	return &EventRouter{
		sink:   sink,
		lastAt: make(map[model.EventKey]time.Time),
	}
}

func knownEvent(t model.EventType) bool {
	return t.Known()
}

// Route 把事件路由为提醒。
// 关键：所有事件（包括 baby_cry）都只进入 ReminderSink，绝不调用 PTZ/Talk/Record。
func (r *EventRouter) Route(ctx context.Context, event model.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !deviceIDPattern.MatchString(event.DeviceID) || !knownEvent(event.Type) {
		return model.ErrUnsupported
	}
	if r.sink == nil {
		return fmt.Errorf("提醒输出未配置")
	}
	key := event.Key()
	now := time.Now()
	r.mu.Lock()
	if last, exists := r.lastAt[key]; exists && now.Sub(last) < CooldownWindow() {
		r.mu.Unlock()
		return nil // 限流，避免通知轰炸
	}
	if len(r.lastAt) >= 4096 {
		// 容量用尽时淘汰最早的冷却记录，不能因此丢弃新通道的首次提醒。
		var oldest model.EventKey
		var first time.Time
		for k, at := range r.lastAt {
			if now.Sub(at) >= CooldownWindow() {
				delete(r.lastAt, k)
				continue
			}
			if first.IsZero() || at.Before(first) {
				oldest, first = k, at
			}
		}
		if len(r.lastAt) >= 4096 {
			delete(r.lastAt, oldest)
		}
	}
	r.lastAt[key] = now
	r.mu.Unlock()

	text := reminderText(event.Type)
	// 婴儿哭声使用专用文案；其他"仅提醒"事件（如国标告警）保留各自文案，
	// 一律不得触发执行器，只通知人工查看。
	if event.Type == model.EventBabyCry {
		text = BabyCryReminderText()
	}
	return r.sink.Notify(ctx, Reminder{
		DeviceID:  event.DeviceID,
		Type:      event.Type,
		Text:      text,
		Timestamp: now,
	})
}

func reminderText(eventType model.EventType) string {
	switch eventType {
	case model.EventMotion:
		return "检测到画面变动，请人工查看确认。"
	case model.EventHuman:
		return "检测到疑似人形，请人工查看确认。"
	case model.EventSound:
		return "检测到异常声音，请人工查看确认。"
	case model.EventAreaIntrusion:
		return "检测到区域入侵，请人工查看确认。"
	case model.EventLineCross:
		return "检测到越线，请人工查看确认。"
	case model.EventLoiter:
		return "检测到逗留，请人工查看确认。"
	case model.EventVideoTamper:
		return "设备报告镜头或画面可能被遮挡，请人工查看确认。"
	case model.EventFaceRecognized:
		return "检测到与本地登记样本相似的人脸，请人工查看确认。"
	case model.EventBabyFaceCovered:
		return "检测到疑似婴儿面部遮挡，请人工查看确认。本提醒仅作辅助，非安全保证，不可无人值守依赖。"
	case model.EventBabyCry:
		return BabyCryReminderText()
	case model.EventGB28181Alarm:
		return "国标设备上报告警，请人工查看确认。"
	default:
		return "检测到事件，请人工查看确认。"
	}
}

// LogReminderSink 是提醒输出的本地日志实现，不访问网络、不携带任何媒体数据。
type LogReminderSink struct {
	Log func(string)
}

// Notify 输出脱敏提醒文本。
func (s *LogReminderSink) Notify(ctx context.Context, reminder Reminder) error {
	if s.Log == nil {
		return nil
	}
	s.Log(fmt.Sprintf("[提醒] %s %s: %s", reminder.DeviceID, reminder.Type, reminder.Text))
	return nil
}
