// Package protocol 定义五类摄像头协议适配器的统一接口与实现。
// 平台不自己实现 RTSP/RTP 协议栈：所有流统一由本地 go2rtc 通过 REST API 动态管理。
package protocol

import (
	"context"
	"fmt"
	"net/http"

	"camera-hub/internal/model"
)

// Adapter 是协议适配器统一接口。
// 执行器安全不在此接口层保证：PTZ/Talk 的调用方必须来自 control 层校验过的人工会话。
type Adapter interface {
	// Device 返回该适配器对应的统一设备模型。
	Device() *model.Device
	// StreamURL 确保流已在 go2rtc 注册并返回平台侧播放地址。
	StreamURL(ctx context.Context) (string, error)
	// PTZ 执行一次云台动作；Direction == stop 表示立即停止。
	PTZ(ctx context.Context, cmd model.PTZCommand) error
	// Audio 打开/关闭设备声音采集。
	Audio(ctx context.Context, on bool) error
	// Talk 打开/关闭对讲音频链路；默认关闭且受人工会话约束。
	Talk(ctx context.Context, on bool) error
	// Events 返回设备事件流；不支持事件的适配器返回 ErrUnsupported。
	Events(ctx context.Context) (<-chan model.Event, error)
}

// Closer 是可选扩展：适配器持有资源（如小米 H.265 转码额度）时必须实现，
// 由 Hub 在设备删除/重建时调用，避免额度或其他资源泄漏。
type Closer interface {
	Close() error
}

// SourceProvider 是可选扩展：返回原始媒体源地址，供本地录像 ffmpeg 直接消费。
// 不支持直接源（如小米 xiaomi:// 源）的适配器返回 ErrUnsupported，录制应由 go2rtc 侧承担。
type SourceProvider interface {
	SourceURL(ctx context.Context) (string, error)
}

// NewAdapter 根据设备配置构造对应协议适配器。
// httpClient 必须来自 control.NewEgressHTTPClient（出站默认拒绝 + 白名单）。
func NewAdapter(cfg model.DeviceConfig, httpClient *http.Client, go2rtc *Go2RTCClient, transcode model.TranscodeConfig, limiter *TranscodeLimiter) (Adapter, error) {
	if httpClient == nil {
		return nil, fmt.Errorf("协议适配器需要受出站白名单约束的 HTTP 客户端")
	}
	if err := cfg.NormalizeTalkProtocol(); err != nil {
		return nil, err
	}
	switch cfg.PreviewMode {
	case "", "demand", "balanced", "always":
	default:
		return nil, model.ErrUnsupported
	}
	switch cfg.PreviewBitrate {
	case "", "auto", "1", "2", "3", "4", "5", "6", "7", "8":
	default:
		return nil, fmt.Errorf("%w: 预览码率无效", model.ErrUnsupported)
	}
	switch cfg.XiaomiSubtype {
	case "", "auto":
	case "0", "1", "2", "3", "4", "5":
		if cfg.Protocol != model.ProtocolXiaomi {
			return nil, model.ErrUnsupported
		}
	default:
		return nil, fmt.Errorf("%w: 小米画质参数无效", model.ErrUnsupported)
	}
	switch cfg.ONVIFVideo {
	case "", "auto":
	case "rtsp":
		if cfg.Protocol != model.ProtocolONVIF || RTSPWithCredentials(cfg.RTSPURL, "", "") == "" {
			return nil, fmt.Errorf("%w: 请填写 RTSP 主码流地址", model.ErrUnsupported)
		}
	default:
		return nil, model.ErrUnsupported
	}
	if cfg.ONVIFLowPreview && cfg.Protocol != model.ProtocolONVIF {
		return nil, fmt.Errorf("%w: 仅 ONVIF 设备可设置低清预览", model.ErrUnsupported)
	}
	switch cfg.Protocol {
	case model.ProtocolXM:
		if cfg.XMChannel < 0 || cfg.XMChannel > 255 {
			return nil, fmt.Errorf("%w: XM 通道范围为 0–255", model.ErrUnsupported)
		}
		return NewXMAdapter(cfg, httpClient, go2rtc), nil
	case model.ProtocolRTSP:
		return NewRTSPAdapter(cfg, go2rtc), nil
	case model.ProtocolONVIF:
		a := NewONVIFAdapter(cfg, httpClient, go2rtc)
		if transcode.Enabled && cfg.TranscodeH264 {
			a.limiter = limiter
		}
		return a, nil
	case model.ProtocolGB28181:
		return NewGB28181Adapter(cfg, httpClient, go2rtc), nil
	case model.ProtocolXiaomi:
		return NewXiaomiAdapter(cfg, go2rtc, transcode.Enabled, transcode.TargetCodec, limiter), nil
	default:
		return nil, fmt.Errorf("不支持的协议: %s", cfg.Protocol)
	}
}

// newDevice 由配置构造统一设备模型。
func newDevice(cfg model.DeviceConfig) *model.Device {
	return &model.Device{
		ID:       cfg.ID,
		Name:     cfg.Name,
		Protocol: cfg.Protocol,

		Enabled:       cfg.Enabled,
		Capabilities:  cfg.Capabilities,
		XiaomiSubtype: cfg.XiaomiSubtype, PreviewMode: cfg.PreviewMode, PreviewBitrate: cfg.PreviewBitrate, ONVIFVideo: cfg.ONVIFVideo,
		TranscodeH264:   cfg.TranscodeH264,
		ONVIFLowPreview: cfg.ONVIFLowPreview,
		TalkProtocol:    cfg.TalkProtocol,
	}
}

// TalkAudioWriter 只接收已经鉴权的 8 kHz G.711 A-law 单声道分帧。
type TalkAudioWriter interface {
	WriteTalkAudio(context.Context, []byte) error
}
