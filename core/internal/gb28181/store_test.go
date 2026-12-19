package gb28181

import (
	"context"
	"testing"

	gbsip "github.com/mickeyzzc/gb28181-go/platform/sip"
)

// TestMemoryStoreSnapshot 验证设备/目录快照与离线标记。
func TestMemoryStoreSnapshot(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	device := gbsip.GB28181Device{ID: "34020000001320000001", Name: "H680", Status: "online"}
	channel := gbsip.GB28181Channel{ID: "34020000001320000001", DeviceID: device.ID, Name: "通道 1", Status: "idle"}
	if err := store.UpsertGB28181Device(ctx, device); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertGB28181Channel(ctx, channel); err != nil {
		t.Fatal(err)
	}
	devices, err := store.ListGB28181Devices(ctx)
	if err != nil || len(devices) != 1 || devices[0].ID != device.ID {
		t.Fatalf("设备快照错误: %v %v", devices, err)
	}
	channels, err := store.ListGB28181Channels(ctx, device.ID)
	if err != nil || len(channels) != 1 || channels[0].Name != "通道 1" {
		t.Fatalf("通道快照错误: %v %v", channels, err)
	}
	if got, ok := store.getChannel(channel.ID); !ok || got.DeviceID != device.ID {
		t.Fatalf("按编号查询通道失败: %+v %v", got, ok)
	}
	if err := store.MarkDeviceOffline(ctx, device.ID); err != nil {
		t.Fatal(err)
	}
	devices, _ = store.ListGB28181Devices(ctx)
	if devices[0].Status != "offline" {
		t.Fatalf("离线标记未生效: %+v", devices[0])
	}
	if err := store.DeleteGB28181Device(ctx, device.ID); err != nil {
		t.Fatal(err)
	}
	devices, _ = store.ListGB28181Devices(ctx)
	channels, _ = store.ListGB28181Channels(ctx, device.ID)
	if len(devices) != 0 || len(channels) != 0 {
		t.Fatal("删除设备应同时清理其通道")
	}
}

// TestMemoryStoreCallbacks 验证新设备/新通道只回调一次。
func TestMemoryStoreCallbacks(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	deviceCount, channelCount := 0, 0
	store.setCallbacks(func(gbsip.GB28181Device) { deviceCount++ }, func(gbsip.GB28181Channel) { channelCount++ })
	device := gbsip.GB28181Device{ID: "34020000001320000002", Status: "online"}
	channel := gbsip.GB28181Channel{ID: "34020000001320000003", DeviceID: device.ID}
	for i := 0; i < 2; i++ {
		_ = store.UpsertGB28181Device(ctx, device)
		_ = store.UpsertGB28181Channel(ctx, channel)
	}
	if deviceCount != 1 || channelCount != 1 {
		t.Fatalf("新对象回调应只触发一次: device=%d channel=%d", deviceCount, channelCount)
	}
}
