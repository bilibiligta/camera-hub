package algorithm

import (
	"context"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

type captureSink struct {
	reminders []Reminder
}

func (s *captureSink) Notify(ctx context.Context, reminder Reminder) error {
	s.reminders = append(s.reminders, reminder)
	return nil
}

// TestBabyCryReminderOnly 验证 SEC-BABY-01：baby_cry 只生成提醒，
// 文案包含"请人工查看确认"与"非安全保证"，且不具备任何执行器字段。
func TestBabyCryReminderOnly(t *testing.T) {
	sink := &captureSink{}
	router := NewEventRouter(sink)
	event := model.Event{
		DeviceID:  "device-placeholder",
		Type:      model.EventBabyCry,
		Timestamp: time.Now(),
		Data:      map[string]interface{}{"topic": "baby_cry"},
	}
	if err := router.Route(context.Background(), event); err != nil {
		t.Fatalf("提醒路由失败: %v", err)
	}
	if len(sink.reminders) != 1 {
		t.Fatalf("应只产生一条提醒，实际 %d 条", len(sink.reminders))
	}
	reminder := sink.reminders[0]
	if !strings.Contains(reminder.Text, "请人工查看确认") {
		t.Fatalf("提醒必须提示人工确认: %s", reminder.Text)
	}
	if !strings.Contains(reminder.Text, "非安全保证") {
		t.Fatalf("提醒必须声明非安全保证: %s", reminder.Text)
	}
	if strings.Contains(reminder.Text, "安全/正常") {
		t.Fatalf("提醒不得使用确定性措辞: %s", reminder.Text)
	}
	if !event.Type.IsReminderOnly() {
		t.Fatal("baby_cry 必须被标记为仅提醒事件")
	}
}

// TestReminderCooldown 验证通知限流，避免高频事件刷屏。
func TestReminderCooldown(t *testing.T) {
	sink := &captureSink{}
	router := NewEventRouter(sink)
	event := model.Event{DeviceID: "device-placeholder", Type: model.EventMotion, Timestamp: time.Now()}
	for i := 0; i < 5; i++ {
		if err := router.Route(context.Background(), event); err != nil {
			t.Fatalf("提醒路由失败: %v", err)
		}
	}
	if len(sink.reminders) != 1 {
		t.Fatalf("冷却期内应只产生一条提醒，实际 %d 条", len(sink.reminders))
	}
}

func TestCooldownSeparatesChannelAndSource(t *testing.T) {
	sink := &captureSink{}
	r := NewEventRouter(sink)
	for _, data := range []map[string]any{
		{"source": "onvif", "channel": 0}, {"source": "onvif", "channel": 0}, {"source": "onvif", "channel": 1}, {"detector": "local-motion"},
	} {
		if err := r.Route(t.Context(), model.Event{DeviceID: "sample", Type: model.EventMotion, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.reminders) != 3 {
		t.Fatal("independent notifications merged")
	}
}
