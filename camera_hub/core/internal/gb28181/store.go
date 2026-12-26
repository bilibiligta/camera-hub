package gb28181

import (
	"context"
	"sort"
	"sync"

	"camera-hub/internal/diagnostics"

	gbsip "github.com/mickeyzzc/gb28181-go/platform/sip"
)

// MemoryStore 是 gb28181-go DeviceStore 接口的内存实现。
// 它只镜像 SIP 注册/目录状态供 REST 快照使用，不持久化凭据，也不驱动任何执行器。
type MemoryStore struct {
	mu       sync.RWMutex
	devices  map[string]gbsip.GB28181Device
	channels map[string]gbsip.GB28181Channel

	onDevice  func(gbsip.GB28181Device)
	onChannel func(gbsip.GB28181Channel)
}

// newMemoryStore 构造空的内存设备表。
func newMemoryStore() *MemoryStore {
	return &MemoryStore{
		devices:  make(map[string]gbsip.GB28181Device),
		channels: make(map[string]gbsip.GB28181Channel),
	}
}

// setCallbacks 安装新设备/新通道通知。回调在锁外执行，避免 SIP 处理路径被阻塞。
func (m *MemoryStore) setCallbacks(onDevice func(gbsip.GB28181Device), onChannel func(gbsip.GB28181Channel)) {
	m.mu.Lock()
	m.onDevice, m.onChannel = onDevice, onChannel
	m.mu.Unlock()
}

// UpsertGB28181Device 写入或更新设备注册信息。
func (m *MemoryStore) UpsertGB28181Device(_ context.Context, device gbsip.GB28181Device) error {
	m.mu.Lock()
	old, existed := m.devices[device.ID]
	// 心跳只带状态和时间，设备信息、注册续期也只提交各自的字段。
	if device.Name == "" {
		device.Name = old.Name
	}
	if device.Manufacturer == "" {
		device.Manufacturer = old.Manufacturer
	}
	if device.Model == "" {
		device.Model = old.Model
	}
	if device.RegisteredAt.IsZero() {
		device.RegisteredAt = old.RegisteredAt
	}
	if device.LastKeepalive.Before(old.LastKeepalive) {
		device.LastKeepalive = old.LastKeepalive
	}
	m.devices[device.ID] = device
	cb := m.onDevice
	m.mu.Unlock()
	if device.Status == "online" && (!existed || old.Status != "online") {
		diagnostics.RecordAction(diagnostics.ActionDeviceOnline)
	} else if device.Status == "offline" && old.Status == "online" {
		diagnostics.RecordAction(diagnostics.ActionDeviceOffline)
	}
	if cb != nil && (!existed || old.Status != device.Status) {
		cb(device)
	}
	return nil
}

// UpsertGB28181Channel 写入或更新设备目录通道。
func (m *MemoryStore) UpsertGB28181Channel(_ context.Context, channel gbsip.GB28181Channel) error {
	m.mu.Lock()
	old, existed := m.channels[channel.ID]
	if old.DeviceID == channel.DeviceID {
		if channel.CameraID == "" {
			channel.CameraID = old.CameraID
		}
		if channel.Name == "" {
			channel.Name = old.Name
		}
	}
	m.channels[channel.ID] = channel
	cb := m.onChannel
	m.mu.Unlock()
	if !existed && cb != nil {
		cb(channel)
	}
	return nil
}

// ListGB28181Devices 返回已注册设备快照（按 ID 排序）。
func (m *MemoryStore) ListGB28181Devices(context.Context) ([]gbsip.GB28181Device, error) {
	m.mu.RLock()
	out := make([]gbsip.GB28181Device, 0, len(m.devices))
	for _, device := range m.devices {
		out = append(out, device)
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ListGB28181Channels 返回指定设备的通道快照（按通道 ID 排序）。
func (m *MemoryStore) ListGB28181Channels(_ context.Context, deviceID string) ([]gbsip.GB28181Channel, error) {
	m.mu.RLock()
	out := make([]gbsip.GB28181Channel, 0, 8)
	for _, channel := range m.channels {
		if channel.DeviceID == deviceID {
			out = append(out, channel)
		}
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// getChannel 按通道编号查询（供点流路径解析所属设备）。
func (m *MemoryStore) getChannel(channelID string) (gbsip.GB28181Channel, bool) {
	m.mu.RLock()
	channel, ok := m.channels[channelID]
	m.mu.RUnlock()
	return channel, ok
}

// MarkDeviceOffline 心跳超时后把设备标记为离线。
func (m *MemoryStore) MarkDeviceOffline(_ context.Context, id string) error {
	m.mu.Lock()
	if device, ok := m.devices[id]; ok {
		if device.Status == "online" {
			diagnostics.RecordAction(diagnostics.ActionDeviceOffline)
		}
		device.Status = "offline"
		m.devices[id] = device
	}
	m.mu.Unlock()
	return nil
}

// BindChannelCamera 保存通道与平台摄像机的绑定关系（仅用于展示，不驱动设备）。
func (m *MemoryStore) BindChannelCamera(_ context.Context, channelID, cameraID string) error {
	m.mu.Lock()
	if channel, ok := m.channels[channelID]; ok {
		channel.CameraID = cameraID
		m.channels[channelID] = channel
	}
	m.mu.Unlock()
	return nil
}

// DeleteGB28181Device 删除设备及其通道。
func (m *MemoryStore) DeleteGB28181Device(_ context.Context, id string) error {
	m.mu.Lock()
	delete(m.devices, id)
	for channelID, channel := range m.channels {
		if channel.DeviceID == id {
			delete(m.channels, channelID)
		}
	}
	m.mu.Unlock()
	return nil
}

// GetGB28181Device 按编号查询单个设备。
func (m *MemoryStore) GetGB28181Device(_ context.Context, id string) (*gbsip.GB28181Device, error) {
	m.mu.RLock()
	device, ok := m.devices[id]
	m.mu.RUnlock()
	if !ok {
		return nil, nil
	}
	return &device, nil
}

// DeleteGB28181Channel 删除单个通道。
func (m *MemoryStore) DeleteGB28181Channel(_ context.Context, channelID string) error {
	m.mu.Lock()
	delete(m.channels, channelID)
	m.mu.Unlock()
	return nil
}
