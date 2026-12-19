package protocol

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"camera-hub/internal/model"
)

// XiaomiAdapter 通过 go2rtc 内置的 xiaomi:// 源接入小米摄像头（MISS / cs2 会话）。
// 隐私边界：账号由用户在本地 go2rtc 配置中填入，平台不存储、不代理、不外传任何小米云凭据；
// 设备与厂商云之间的通信属设备固有行为，平台不主动发起任何云端访问（见 SEC-PRIV-02）。
type XiaomiAdapter struct {
	device       *model.Device
	deviceID     string
	modelID      string
	go2rtc       *Go2RTCClient
	transcode    bool
	targetCodec  string
	limiter      *TranscodeLimiter
	mu           sync.Mutex
	reservedSlot bool
}

// NewXiaomiAdapter 构造小米适配器。
// 小米原生 H.265 需转 H.264；转码额度由 TranscodeLimiter 统一限制。
func NewXiaomiAdapter(cfg model.DeviceConfig, go2rtc *Go2RTCClient, transcodeEnabled bool, targetCodec string, limiter *TranscodeLimiter) *XiaomiAdapter {
	if targetCodec == "" {
		targetCodec = "H264"
	}
	return &XiaomiAdapter{
		device:      newDevice(cfg),
		deviceID:    cfg.XiaomiDeviceID,
		modelID:     cfg.XiaomiModel,
		go2rtc:      go2rtc,
		transcode:   transcodeEnabled && cfg.TranscodeH264,
		targetCodec: targetCodec,
		limiter:     limiter,
	}
}

// Device 返回统一设备模型。
func (a *XiaomiAdapter) Device() *model.Device { return a.device }

// SourceURL 不支持：xiaomi:// 源只能由 go2rtc 消费，ffmpeg 无法直接读取。
// 如需本地录像，请由 go2rtc 侧录制或配置其 RTSP 输出后再接入。
func (a *XiaomiAdapter) SourceURL(ctx context.Context) (string, error) {
	return "", model.ErrUnsupported
}

// StreamURL 注册 xiaomi:// 源到 go2rtc。账号/令牌由 go2rtc 侧本地配置，不经过本平台。
// XiaomiDeviceID 兼容两种写法：
//  1. 裸设备标识（如 "123456"）→ 自动补 xiaomi:// 前缀与 model 参数；
//  2. 完整源地址（如 "xiaomi://userID:region@ip?did=xxx&model=yyy"）→ 直接复用，
//     由登录向导从 go2rtc 设备列表回填，避免重复拼接 scheme 导致拉流失败。
func (a *XiaomiAdapter) StreamURL(ctx context.Context) (string, error) {
	raw := strings.TrimSpace(a.deviceID)
	if raw == "" {
		return "", fmt.Errorf("小米设备标识未配置")
	}

	a.mu.Lock()
	if a.transcode && !a.reservedSlot && a.limiter.TryAcquire() {
		a.reservedSlot = true
		// 额度用尽时不转码，回退为设备原生编码，避免 CPU 过载。
	}
	transcode := a.reservedSlot
	a.mu.Unlock()

	// 完整 URL 与裸标识统一走 URL 解析，合并参数而非二次拼接。
	source := raw
	if !strings.HasPrefix(source, "xiaomi://") {
		source = "xiaomi://" + source
	}
	parsed, err := url.Parse(source)
	if err != nil {
		return "", fmt.Errorf("小米设备地址非法: %w", err)
	}
	query := parsed.Query()
	if strings.TrimSpace(a.modelID) != "" && query.Get("model") == "" {
		query.Set("model", a.modelID)
	}
	if transcode && query.Get("transcode") == "" {
		query.Set("transcode", a.targetCodec)
	}
	parsed.RawQuery = query.Encode()
	source = parsed.String()

	if err := a.go2rtc.EnsureStream(ctx, a.device.ID, source); err != nil {
		return "", err
	}
	a.device.StreamURL = a.go2rtc.StreamURL(a.device.ID)
	return a.device.StreamURL, nil
}

// PTZ 限制：当前 go2rtc 的 cs2 会话未暴露通用的小米云台控制 API。
// 首版不提供平台侧小米云台；如需云台请使用设备厂商本地客户端。
// 未来若 go2rtc 增加 cs2 PTZ 能力，可在此处实现，但仍须经 control 层人工会话校验。
func (a *XiaomiAdapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	return model.ErrUnsupported
}

// Close 归还转码额度并复位标记。设备删除/重建时必须调用，否则额度只增不减。
func (a *XiaomiAdapter) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reservedSlot {
		a.limiter.Release()
		a.reservedSlot = false
	}
	return nil
}

// Audio 不支持：小米音频由设备自身/go2rtc 源配置决定。
func (a *XiaomiAdapter) Audio(ctx context.Context, on bool) error {
	return model.ErrUnsupported
}

// Talk 限制：小米对讲依赖 cs2 会话能力；当前版本不提供稳定的通用 push-to-talk API。
// 推荐路径：使用 go2rtc WebRTC backchannel（若部署版本支持），且默认关闭、需人工实时发起。
func (a *XiaomiAdapter) Talk(ctx context.Context, on bool) error {
	return model.ErrUnsupported
}

// Events 不支持：小米事件走厂商云，平台侧不订阅、不外传。
func (a *XiaomiAdapter) Events(ctx context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}
