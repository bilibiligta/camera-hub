package algorithm

import (
	"context"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// ONVIFEventDetector 把 ONVIF 协议适配器的事件流接入算法通道。
// 它只转发事件，不执行任何物理动作。
type ONVIFEventDetector struct {
	adapter protocol.Adapter
}

// NewONVIFEventDetector 构造 ONVIF 事件适配器。
func NewONVIFEventDetector(adapter protocol.Adapter) *ONVIFEventDetector {
	return &ONVIFEventDetector{adapter: adapter}
}

// Name 返回适配器名称。
func (d *ONVIFEventDetector) Name() string { return "onvif_events" }

// Start 转发事件到统一通道。
func (d *ONVIFEventDetector) Start(ctx context.Context, device *model.Device, out chan<- model.Event) error {
	events, err := d.adapter.Events(ctx)
	if err != nil {
		return err
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-events:
				if !ok {
					return
				}
				select {
				case out <- event:
				default:
					// 通道积压时丢弃，避免阻塞事件源。
				}
			}
		}
	}()
	return nil
}

// Close 无需额外资源；事件协程由 ctx 取消。
func (d *ONVIFEventDetector) Close() error { return nil }
