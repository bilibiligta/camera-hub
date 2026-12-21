package protocol

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"camera-hub/internal/model"
)

// RTSPAdapter 把 RTSP 源注册进 go2rtc，平台侧只持有 go2rtc 播放地址。
// 云台与设备事件需要独立协议。对讲可使用标准回传轨或显式选择 MULTITRANS。
type RTSPAdapter struct {
	relayTalk *RelayTalk
	device    *model.Device
	source    string
	go2rtc    *Go2RTCClient
}

// NewRTSPAdapter 构造 RTSP 适配器。
func NewRTSPAdapter(cfg model.DeviceConfig, go2rtc *Go2RTCClient) *RTSPAdapter {
	source := cfg.RTSPURL
	if strings.TrimSpace(source) == "" {
		source = cfg.StreamURL
	}
	source = RTSPWithCredentials(source, cfg.Username, cfg.Password)
	a := &RTSPAdapter{
		relayTalk: NewRelayTalk(go2rtc, cfg.ID),
		device:    newDevice(cfg),
		source:    source,
		go2rtc:    go2rtc,
	}
	if cfg.TalkProtocol == model.TalkProtocolMultitrans {
		a.relayTalk.multitransSource = a.SourceURL
	}
	return a
}

// Device 返回统一设备模型。
func (a *RTSPAdapter) Device() *model.Device { return a.device }

// SourceURL 返回原始 RTSP 源地址，供本地录像使用。
func (a *RTSPAdapter) SourceURL(ctx context.Context) (string, error) {
	if a.source == "" {
		return "", fmt.Errorf("RTSP 源地址未配置")
	}
	return a.source, nil
}

// StreamURL 注册流到 go2rtc 并返回播放地址。
func (a *RTSPAdapter) StreamURL(ctx context.Context) (string, error) {
	if _, err := a.SourceURL(ctx); err != nil {
		return "", err
	}
	if err := a.go2rtc.EnsureStream(ctx, a.device.ID, a.source); err != nil {
		return "", err
	}
	return a.go2rtc.StreamURL(a.device.ID), nil
}

// PTZ 不支持：RTSP 无标准云台控制协议，需改用 ONVIF 接入。
func (a *RTSPAdapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	return model.ErrUnsupported
}

// Audio 不支持：RTSP 无统一音频开关，需改用 ONVIF 接入。
func (a *RTSPAdapter) Audio(ctx context.Context, on bool) error {
	return model.ErrUnsupported
}

func (a *RTSPAdapter) Talk(ctx context.Context, on bool) error {
	return a.relayTalk.Talk(ctx, on)
}
func (a *RTSPAdapter) WriteTalkAudio(ctx context.Context, audio []byte) error {
	return a.relayTalk.WriteTalkAudio(ctx, audio)
}

// Events 不支持：RTSP 无标准事件订阅，需改用 ONVIF。
func (a *RTSPAdapter) Events(ctx context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}

// RTSPWithCredentials 只处理 RTSP URL；优先使用表单显式填写的账号。
func RTSPWithCredentials(raw, username, password string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "rtsp" && u.Scheme != "rtsps") || u.Hostname() == "" {
		return ""
	}
	if username != "" {
		u.User = url.UserPassword(username, password)
	}
	return u.String()
}

func (a *RTSPAdapter) Close() error {
	return a.relayTalk.Talk(context.Background(), false)
}
