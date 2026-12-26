package algorithm

import (
	"context"
	"time"

	"camera-hub/internal/model"
)

// ONVIFEventDetector 把指定设备的事件接入插件通道，不持有设备控制接口。
type ONVIFEventDetector struct {
	id     string
	source EventSource
}

func NewONVIFEventDetector(adapter interface {
	EventSource
	Device() *model.Device
}) *ONVIFEventDetector {
	d := &ONVIFEventDetector{source: adapter}
	if adapter != nil {
		if device := adapter.Device(); device != nil {
			d.id = device.ID
		}
	}
	return d
}

func (d *ONVIFEventDetector) Name() string { return "onvif_events:" + d.id }

func (d *ONVIFEventDetector) Start(ctx context.Context, device *model.Device, out chan<- model.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if device == nil || device.ID != d.id || !deviceIDPattern.MatchString(d.id) || d.source == nil || out == nil {
		return model.ErrUnsupported
	}
	events, err := d.source.Events(ctx)
	if err != nil {
		return err
	}
	if events == nil {
		return model.ErrUnsupported
	}
	go forwardEvents(ctx, events, d.id, model.ProtocolONVIF, out, nil)
	return nil
}

// Close 无需额外资源，Registry 在 Close 之前取消订阅上下文。
func (d *ONVIFEventDetector) Close() error { return nil }

// 不把原始事件、媒体、设备返回的地址或自定义字段传递给 SSE / MQTT。
func forwardEvents(ctx context.Context, events <-chan model.Event, id string, protocol model.Protocol, out chan<- model.Event, observe func(model.EventType, map[string]any)) {
	if events == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-events:
			if !ok || ctx.Err() != nil {
				return
			}
			if (e.DeviceID != "" && e.DeviceID != id) || !knownEvent(e.Type) {
				continue
			}
			e.DeviceID = id
			if e.Timestamp.IsZero() {
				e.Timestamp = time.Now()
			}
			data := e.Data
			e.Data = nil
			if protocol.SupportsEventSubscription() {
				e.Data = map[string]any{"source": string(protocol)}
				if ch, ok := data["channel"].(int); ok && ch >= 0 && ch <= 65535 {
					e.Data["channel"] = ch
				}
			}
			select {
			case out <- e:
				if observe != nil {
					observe(e.Type, data)
				}
			case <-ctx.Done():
				return
			}
		}
	}
}
