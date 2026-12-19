package protocol

import (
	"context"
	"fmt"
	"strings"

	"camera-hub/internal/model"
)

// RTSPAdapter 把 RTSP 源注册进 go2rtc，平台侧只持有 go2rtc 播放地址。
// RTSP 本身没有标准的云台/对讲/事件协议；需要这些能力时请用 ONVIF 协议接入同一设备。
type RTSPAdapter struct {
	device *model.Device
	source string
	go2rtc *Go2RTCClient
}

// NewRTSPAdapter 构造 RTSP 适配器。
func NewRTSPAdapter(cfg model.DeviceConfig, go2rtc *Go2RTCClient) *RTSPAdapter {
	source := cfg.RTSPURL
	if strings.TrimSpace(source) == "" {
		source = cfg.StreamURL
	}
	return &RTSPAdapter{
		device: newDevice(cfg),
		source: source,
		go2rtc: go2rtc,
	}
}

// Device 返回统一设备模型。
func (a *RTSPAdapter) Device() *model.Device { return a.device }

// SourceURL 返回原始 RTSP 源地址，供本地录像使用。
func (a *RTSPAdapter) SourceURL(ctx context.Context) (string, error) {
	if strings.TrimSpace(a.source) == "" {
		return "", fmt.Errorf("RTSP 源地址未配置")
	}
	return a.source, nil
}

// StreamURL 注册流到 go2rtc 并返回播放地址。
func (a *RTSPAdapter) StreamURL(ctx context.Context) (string, error) {
	if err := a.go2rtc.EnsureStream(ctx, a.device.ID, a.source); err != nil {
		return "", err
	}
	a.device.StreamURL = a.go2rtc.StreamURL(a.device.ID)
	return a.device.StreamURL, nil
}

// PTZ 不支持：RTSP 无标准云台控制协议，需改用 ONVIF 接入。
func (a *RTSPAdapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	return model.ErrUnsupported
}

// Audio 不支持：RTSP 无统一音频开关，需改用 ONVIF 接入。
func (a *RTSPAdapter) Audio(ctx context.Context, on bool) error {
	return model.ErrUnsupported
}

// Talk 不支持：RTSP 无标准对讲协议，需改用 ONVIF/go2rtc WebRTC backchannel。
func (a *RTSPAdapter) Talk(ctx context.Context, on bool) error {
	return model.ErrUnsupported
}

// Events 不支持：RTSP 无标准事件订阅，需改用 ONVIF。
func (a *RTSPAdapter) Events(ctx context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}
