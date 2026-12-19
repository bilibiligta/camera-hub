package algorithm

import (
	"context"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

// TestGB28181AlarmReminderOnly 验证国标告警只生成提醒，且文案不会误用婴儿哭声提示。
// EventRouter 结构里没有执行器依赖，因此不可能由国标告警驱动云台/对讲/门锁。
func TestGB28181AlarmReminderOnly(t *testing.T) {
	sink := &captureSink{}
	router := NewEventRouter(sink)
	event := model.Event{
		DeviceID:  "34020000001320000001",
		Type:      model.EventGB28181Alarm,
		Timestamp: time.Now(),
		Data:      map[string]interface{}{"method": "2"},
	}
	if err := router.Route(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if len(sink.reminders) != 1 {
		t.Fatalf("国标告警应只生成一条提醒，实际 %d 条", len(sink.reminders))
	}
	text := sink.reminders[0].Text
	if !strings.Contains(text, "国标设备") || !strings.Contains(text, "请人工查看确认") {
		t.Fatalf("国标告警文案错误: %s", text)
	}
	if strings.Contains(text, "婴儿") {
		t.Fatalf("国标告警不得误用婴儿哭声文案: %s", text)
	}
	if !event.Type.IsReminderOnly() {
		t.Fatal("国标告警必须标记为仅提醒事件")
	}
}
