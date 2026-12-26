package protocol

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"camera-hub/internal/model"
)

// RTSPAdapter 在平台内解析设备源。预览、录像、分析按需共用媒体连接。
// 云台与设备事件需要独立协议。对讲可使用标准回传轨或显式选择 MULTITRANS。
type RTSPAdapter struct {
	*nativeMedia
	device *model.Device
	source string
}

// NewRTSPAdapter 保留旧工厂签名，只从共享 HTTP 客户端提取出站拨号器。
// 未注入拨号器时可以生成平台入口，实际取流或对讲会返回错误。
func NewRTSPAdapter(cfg model.DeviceConfig, legacy *Go2RTCClient) *RTSPAdapter {
	var opts nativeOptions
	if legacy != nil {
		opts.client = legacy.HTTP
	}
	return newRTSPAdapter(cfg, opts)
}

func newRTSPAdapter(cfg model.DeviceConfig, opts nativeOptions) *RTSPAdapter {
	source := cfg.RTSPURL
	if strings.TrimSpace(source) == "" {
		source = cfg.StreamURL
	}
	source = RTSPWithCredentials(source, cfg.Username, cfg.Password)
	a := &RTSPAdapter{device: newDevice(cfg), source: source}
	a.nativeMedia = newNativeMedia(cfg, opts, a.SourceURL)
	return a
}

// Device 返回统一设备模型。
func (a *RTSPAdapter) Device() *model.Device { return a.device }

// SourceURL 仅供进程内取流，录像和分析通过 MediaInput 读取本机流。
func (a *RTSPAdapter) SourceURL(ctx context.Context) (string, error) {
	if a.source == "" {
		return "", fmt.Errorf("RTSP 源地址未配置")
	}
	return a.source, nil
}

// StreamURL 返回播放入口，传输握手在实际消费时进行。
func (a *RTSPAdapter) StreamURL(ctx context.Context) (string, error) {
	if _, err := a.SourceURL(ctx); err != nil {
		return "", err
	}
	return a.PreviewURL("main")
}

// PTZ 不支持：RTSP 无标准云台控制协议，需改用 ONVIF 接入。
func (a *RTSPAdapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	return model.ErrUnsupported
}

// Audio 不支持：RTSP 无统一音频开关，需改用 ONVIF 接入。
func (a *RTSPAdapter) Audio(ctx context.Context, on bool) error {
	return model.ErrUnsupported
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
