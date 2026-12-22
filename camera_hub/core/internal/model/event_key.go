package model

import "strconv"

// EventKey 供事件列表与提醒使用，避免同一设备不同通道或不同检测源相互抑制。
type EventKey struct {
	DeviceID                  string
	Kind                      EventType
	Channel, Source, Detector string
}

func (e Event) Key() EventKey {
	key := EventKey{DeviceID: e.DeviceID, Kind: e.Type}
	if e.Type == EventBabyCry {
		return key
	}
	if channel, ok := e.Data["channel"].(int); ok && channel >= 0 && channel <= 65535 {
		key.Channel = strconv.Itoa(channel)
	} else if id, ok := e.Data["channel_id"].(string); ok && len(id) <= 32 {
		key.Channel = id
	}
	if source, ok := e.Data["source"].(string); ok && len(source) <= 64 {
		key.Source = source
	}
	if detector, ok := e.Data["detector"].(string); ok && len(detector) <= 64 {
		key.Detector = detector
	}
	return key
}
