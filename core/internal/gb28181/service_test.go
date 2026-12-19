package gb28181

import (
	"context"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
	gbsip "github.com/mickeyzzc/gb28181-go/platform/sip"
)

// fakeRegistrar 记录 go2rtc 注册调用，不发起任何网络请求。
type fakeRegistrar struct {
	ensured  map[string]string
	deleted  []string
	failNext bool
}

func newFakeRegistrar() *fakeRegistrar {
	return &fakeRegistrar{ensured: make(map[string]string)}
}

func (f *fakeRegistrar) EnsureStream(_ context.Context, name, source string) error {
	if f.failNext {
		return context.DeadlineExceeded
	}
	f.ensured[name] = source
	return nil
}
func (f *fakeRegistrar) DeleteStream(_ context.Context, name string) error {
	f.deleted = append(f.deleted, name)
	return nil
}
func (f *fakeRegistrar) StreamURL(name string) string {
	return "http://go2rtc.test/webrtc/" + name
}

// fakeSink 记录告警事件。国标告警绝不能调用控制器，这里没有任何控制器字段。
type fakeSink struct {
	events []model.Event
}

func (f *fakeSink) Emit(event model.Event) { f.events = append(f.events, event) }

// TestServiceDisabledByDefault 验证未启用时 Start 不监听端口。
func TestServiceDisabledByDefault(t *testing.T) {
	cfg := validTestConfig()
	cfg.Enabled = false
	svc, err := NewService(cfg, newFakeRegistrar(), &fakeSink{})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := svc.Status()
	if status.Enabled || status.Running {
		t.Fatalf("未启用时不应运行: %+v", status)
	}
	if _, err := svc.Play(context.Background(), "34020000001320000001"); err == nil {
		t.Fatal("未运行时点流必须失败")
	}
}

// TestServiceFailClosed 验证启用但缺少密钥时拒绝启动。
func TestServiceFailClosed(t *testing.T) {
	cfg := validTestConfig()
	cfg.Password = ""
	svc, err := NewService(cfg, newFakeRegistrar(), &fakeSink{})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "认证密钥") {
		t.Fatalf("启用无密码必须拒绝启动: %v", err)
	}
	status := svc.Status()
	if status.Running || !strings.Contains(status.LastError, "认证密钥") {
		t.Fatalf("失败状态未记录: %+v", status)
	}
}

// TestServiceSnapshots 验证设备/状态快照字段与脱敏。
func TestServiceSnapshots(t *testing.T) {
	cfg := validTestConfig()
	svc, err := NewService(cfg, newFakeRegistrar(), &fakeSink{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_ = svc.store.UpsertGB28181Device(ctx, gbsip.GB28181Device{
		ID: "34020000001320000001", Name: "赛达 H680", Status: "online", RegisteredAt: time.Now(),
	})
	_ = svc.store.UpsertGB28181Channel(ctx, gbsip.GB28181Channel{
		ID: "34020000001320000002", DeviceID: "34020000001320000001", Name: "通道 1", Status: "idle",
	})
	devices := svc.Devices()
	if len(devices) != 1 || len(devices[0].Channels) != 1 {
		t.Fatalf("设备快照错误: %+v", devices)
	}
	status := svc.Status()
	if status.DeviceCount != 1 || status.OnlineCount != 1 {
		t.Fatalf("状态计数错误: %+v", status)
	}
	if status.SIPHost != "0.0.0.0" || status.SIPPort != "5060" {
		t.Fatalf("SIP 地址解析错误: %+v", status)
	}
	if status.Transport != "udp" || status.ServerID != cfg.ServerID {
		t.Fatalf("状态字段错误: %+v", status)
	}
	// 状态快照绝不能包含认证密钥。
	if strings.Contains(strings.ToLower(strings.TrimSpace(status.LastError)), "secret") {
		t.Fatal("状态快照泄露了密钥")
	}
}

// TestAlarmOnlyNotifies 验证国标告警只转成提醒事件，不触发任何执行器。
func TestAlarmOnlyNotifies(t *testing.T) {
	sink := &fakeSink{}
	svc, err := NewService(validTestConfig(), newFakeRegistrar(), sink)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	svc.alarm <- gbsip.Event{Topic: gbsip.TopicGB28181Alarm, Data: gbsip.GB28181AlarmEvent{
		DeviceID: "34020000001320000001", ChannelID: "34020000001320000002",
		AlarmMethod: "2", AlarmDescription: "移动侦测", ReceivedAt: time.Now(),
	}}
	go svc.alarmLoop(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for len(sink.events) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if len(sink.events) != 1 {
		t.Fatalf("告警应转成一条提醒事件: %+v", sink.events)
	}
	event := sink.events[0]
	if event.Type != model.EventGB28181Alarm || !event.Type.IsReminderOnly() {
		t.Fatalf("告警类型必须是仅提醒: %+v", event)
	}
	if event.DeviceID != "34020000001320000001" || event.Data["method"] != "2" {
		t.Fatalf("告警内容错误: %+v", event)
	}
}
