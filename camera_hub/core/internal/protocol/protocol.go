// Package protocol 定义五类摄像头协议适配器的统一接口与实现。
// 内置 RTSP、ONVIF、XM 与国标使用独立媒体链。小米保留专用 go2rtc 接入。
package protocol

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"camera-hub/internal/model"
)

// Adapter 是协议适配器统一接口。
// 执行器安全不在此接口层保证：PTZ/Talk 的调用方必须来自 control 层校验过的人工会话。
type Adapter interface {
	// Device 返回该适配器对应的统一设备模型。
	Device() *model.Device
	// StreamURL 返回平台侧播放入口，不返回摄像头地址、账号或密码。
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

// PreviewSignaler 由拥有独立 WebRTC 实现的适配器提供。只允许 main/sub
// 和接收型 offer。实现须在 Close 时释放会话，并在 ctx 取消时停止协商。
type PreviewSignaler interface {
	AnswerPreview(ctx context.Context, profile string, offer []byte) ([]byte, error)
}

// MediaBackend 描述小米和自定义适配器可选的中继能力。
type MediaBackend interface {
	EnsureStream(context.Context, string, string) error
	DeleteStream(context.Context, string) error
	StreamURL(string) string
	RelayURL(string) (string, error)
}

// CustomAdapterFactory 用于注册厂商私有协议。注册发生在进程启动阶段，
// 凭据仍由 DeviceConfig 管理，不会写入日志或上传到第三方服务。
type CustomAdapterFactory func(model.DeviceConfig, *http.Client, *Go2RTCClient) (Adapter, error)

var customFactories = struct {
	sync.RWMutex
	items map[string]CustomAdapterFactory
}{items: make(map[string]CustomAdapterFactory)}

// RegisterCustomAdapterFactory 注册一个额外协议适配器。
// 协议名使用小写字母、数字、下划线和短横线，不能覆盖内置协议。
func RegisterCustomAdapterFactory(name string, factory CustomAdapterFactory) error {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || factory == nil {
		return fmt.Errorf("私有协议名称和适配器工厂不能为空")
	}
	for _, r := range name {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return fmt.Errorf("私有协议名称包含无效字符")
		}
	}
	switch model.Protocol(name) {
	case model.ProtocolRTSP, model.ProtocolONVIF, model.ProtocolGB28181, model.ProtocolXiaomi, model.ProtocolXM:
		return fmt.Errorf("不能覆盖内置协议 %q", name)
	}
	customFactories.Lock()
	defer customFactories.Unlock()
	if _, exists := customFactories.items[name]; exists {
		return fmt.Errorf("私有协议 %q 已注册", name)
	}
	customFactories.items[name] = factory
	return nil
}

func init() {
	model.BindProtocolLookup(func(p model.Protocol) bool { return customAdapterFactory(string(p)) != nil })
}

func customAdapterFactory(name string) CustomAdapterFactory {
	customFactories.RLock()
	defer customFactories.RUnlock()
	return customFactories.items[name]
}

// Closer 是可选扩展：适配器持有资源（如小米 H.265 转码额度）时必须实现，
// 由 Hub 在设备删除/重建时调用，避免额度或其他资源泄漏。
type Closer interface {
	Close() error
}

// SourceProvider 提供进程内部使用的媒体源，可能包含设备凭据。
// 原生适配器的外部消费进程须使用 NativeProvider.MediaInput 提供的本机入口。
type SourceProvider interface {
	SourceURL(ctx context.Context) (string, error)
}

// RecordingSourceProvider 按是否需要音轨选择 FFmpeg 可以解码的媒体源。
type RecordingSourceProvider interface {
	SourceProvider
	RecordingSource(ctx context.Context, audio bool) (string, error)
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
	if factory := customAdapterFactory(string(cfg.Protocol)); factory != nil {
		a, err := factory(cfg, httpClient, go2rtc)
		if err != nil {
			return nil, err
		}
		if a == nil || a.Device() == nil || a.Device().ID != cfg.ID || a.Device().Protocol != cfg.Protocol {
			return nil, fmt.Errorf("%w: 私有协议适配器设备标识或协议不匹配", model.ErrUnsupported)
		}
		return a, nil
	}
	opts := nativeOptions{client: httpClient, transcode: transcode, limiter: limiter}
	switch cfg.Protocol {
	case model.ProtocolXM:
		if cfg.XMChannel < 0 || cfg.XMChannel > 255 {
			return nil, fmt.Errorf("%w: XM 通道范围为 0–255", model.ErrUnsupported)
		}
		return newXMAdapter(cfg, opts), nil
	case model.ProtocolRTSP:
		return newRTSPAdapter(cfg, opts), nil
	case model.ProtocolONVIF:
		return newONVIFAdapter(cfg, opts), nil
	case model.ProtocolGB28181:
		return newGB28181Adapter(cfg, opts), nil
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
		TranscodeH264:       cfg.TranscodeH264,
		ONVIFLowPreview:     cfg.ONVIFLowPreview,
		TalkProtocol:        cfg.TalkProtocol,
		PreferredMediaRoute: string(PreferredMediaRoute(cfg)),
	}
}

// TalkAudioWriter 只接收已经鉴权的 8 kHz G.711 A-law 单声道分帧。
type TalkAudioWriter interface {
	WriteTalkAudio(context.Context, []byte) error
}
