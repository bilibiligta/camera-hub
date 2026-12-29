package protocol

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
)

// XiaomiAdapter 保留原始小米会话，供云台、音频回传与录像共享。
// 登录令牌由本机 go2rtc 管理，部分设备需要 go2rtc 访问小米云才能建立连接。
type XiaomiAdapter struct {
	relayTalk   *RelayTalk
	device      *model.Device
	deviceID    string
	modelID     string
	go2rtc      *Go2RTCClient
	transcode   bool
	targetCodec string
	limiter     *TranscodeLimiter
	mu          sync.Mutex
	preview     string
	closed      bool
}

func NewXiaomiAdapter(cfg model.DeviceConfig, go2rtc *Go2RTCClient, transcodeEnabled bool, targetCodec string, limiter *TranscodeLimiter) *XiaomiAdapter {
	relay := NewRelayTalk(go2rtc, cfg.ID)
	relay.xiaomi = true
	return &XiaomiAdapter{
		relayTalk:   relay,
		device:      newDevice(cfg),
		deviceID:    cfg.XiaomiDeviceID,
		modelID:     cfg.XiaomiModel,
		go2rtc:      go2rtc,
		transcode:   transcodeEnabled && cfg.TranscodeH264,
		targetCodec: strings.ToLower(strings.TrimSpace(targetCodec)),
		limiter:     limiter,
	}
}

func (a *XiaomiAdapter) Device() *model.Device { return a.device }

// 仅允许内部设备名作为 FFmpeg 的输入，不能从配置中拼接任意参数。
var streamIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,95}$`)

func (a *XiaomiAdapter) registerSource(ctx context.Context) error {
	if a.closed {
		return model.ErrDisabled
	}
	if !streamIDPattern.MatchString(a.device.ID) {
		return errors.New("小米设备标识无效")
	}
	raw := strings.TrimSpace(a.deviceID)
	if raw == "" {
		return errors.New("小米设备地址未配置")
	}
	// 保留旧配置中的裸标识，也接受登录向导返回的完整 xiaomi:// 地址。
	if !strings.Contains(raw, "://") {
		raw = "xiaomi://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "xiaomi" || parsed.Hostname() == "" || parsed.Fragment != "" {
		return errors.New("小米设备地址无效")
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return errors.New("小米设备参数无效")
	}
	if modelID := strings.TrimSpace(a.modelID); modelID != "" && query.Get("model") == "" {
		query.Set("model", modelID)
	}
	// xiaomi:// 没有 transcode 参数。清除旧版伪参数，转码由独立的 FFmpeg 源完成。
	query.Del("transcode")
	if v := a.device.XiaomiSubtype; v == "auto" {
		query.Del("subtype")
	} else if v != "" {
		query.Set("subtype", v)
	}
	parsed.RawQuery = query.Encode()
	if err := a.go2rtc.EnsureStream(ctx, a.device.ID, parsed.String()); err != nil {
		return err
	}
	return nil
}

// SourceURL 录像使用原码流，避免重复转码，也不把小米地址放入进程参数。
func (a *XiaomiAdapter) SourceURL(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return "", model.ErrDisabled
	}
	if err := a.registerSource(ctx); err != nil {
		return "", err
	}
	return a.go2rtc.RelayURL(a.device.ID)
}

// RawStreamURL 在启动预注册或本地检测时只登记原始流，不占用预览额度。
func (a *XiaomiAdapter) RawStreamURL(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.registerSource(ctx); err != nil {
		return "", err
	}
	return a.go2rtc.StreamURL(a.device.ID), nil
}

// StreamURL 使用独立的预览流。go2rtc 的内存注册 PATCH 每次只能接收一个源。
// 原设备名始终关联 xiaomi://，以便复用同一条支持 Motor 和对讲的连接。
func (a *XiaomiAdapter) StreamURL(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.transcode && a.targetCodec != "" && a.targetCodec != "h264" {
		return "", errors.New("小米预览转码仅支持 H.264")
	}
	if err := a.registerSource(ctx); err != nil {
		return "", err
	}
	if !a.transcode {
		return a.go2rtc.StreamURL(a.device.ID), nil
	}
	name, err := a.limiter.Preview(ctx, a.go2rtc, a.device.ID, a.device.PreviewBitrate)
	if err != nil {
		return "", err
	}
	if name != a.device.ID {
		a.preview = name
	} else {
		a.preview = ""
	}
	return a.go2rtc.StreamURL(name), nil
}

// PreviewStreamName 仅返回后端已注册的名称，不接受浏览器提供的源地址。
func (a *XiaomiAdapter) PreviewStreamName() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.preview != "" {
		return a.preview
	}
	return a.device.ID
}

// 小米步进命令通过 API 层的 XiaomiPTZProxy 和 go2rtc motor 接口发送。
func (a *XiaomiAdapter) PTZ(context.Context, model.PTZCommand) error { return model.ErrUnsupported }

func (a *XiaomiAdapter) Close() error {
	_ = a.relayTalk.Talk(context.Background(), false)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	if a.preview == "" {
		return nil
	}
	name := a.preview
	a.preview = ""
	a.limiter.DropPreview(a.device.ID)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return a.go2rtc.DeleteStream(ctx, name)
}

// 预览静音由播放器实现，不修改摄像机音频配置。
func (a *XiaomiAdapter) Audio(context.Context, bool) error { return model.ErrUnsupported }

func (a *XiaomiAdapter) prepareTalk(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.registerSource(ctx)
}

func (a *XiaomiAdapter) ReconnectTalk(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_ = a.relayTalk.Talk(ctx, false)
	return a.Talk(ctx, true)
}

func (a *XiaomiAdapter) Talk(ctx context.Context, on bool) error {
	if !on {
		return a.relayTalk.Talk(ctx, false)
	}
	// 对讲前幂等刷新小米源，避免 go2rtc 在设备断流后仍保留失效会话。
	// 保留无设备地址的单元测试注入路径，由 RelayTalk 直接模拟媒体服务。
	var err error
	if strings.TrimSpace(a.deviceID) != "" {
		prepareCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = a.prepareTalk(prepareCtx)
		cancel()
		if err != nil {
			diagnostics.Record("xiaomi", "error", "对讲前刷新媒体源失败: "+err.Error())
			return err
		}
	}
	err = a.relayTalk.Talk(ctx, true)
	if err == nil {
		diagnostics.Record("xiaomi", "info", "小米对讲已建立")
		return nil
	}
	diagnostics.Record("xiaomi", "error", "小米对讲首次建立失败: "+err.Error())
	// 设备偶发断流时重新登记一次源再重试，最多两次，避免形成重连风暴。
	if ctx.Err() != nil {
		return err
	}
	if retryErr := a.prepareTalk(ctx); retryErr != nil {
		diagnostics.Record("xiaomi", "error", "小米对讲重试刷新媒体源失败: "+retryErr.Error())
		return err
	}
	if retryErr := a.relayTalk.Talk(ctx, true); retryErr != nil {
		diagnostics.Record("xiaomi", "error", "小米对讲重试失败: "+retryErr.Error())
		return retryErr
	}
	diagnostics.Record("xiaomi", "info", "小米对讲重试后已建立")
	return nil
}

func (a *XiaomiAdapter) WriteTalkAudio(ctx context.Context, audio []byte) error {
	return a.relayTalk.WriteTalkAudio(ctx, audio)
}

// 不订阅厂商云端告警。
func (a *XiaomiAdapter) Events(context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}
