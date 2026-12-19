package protocol

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"camera-hub/internal/model"
)

// GB28181Adapter 是可配置的外部媒体服务器适配器。
// 平台不实现 SIP/GB28181 信令栈：SIP 注册、INVITE、点流由外部媒体服务器（如 ZLMediaKit）完成，
// 本适配器只调用其 REST 播放接口取得输出流地址，并把该地址注册进本地 go2rtc。
// 播放路径与地址全部来自配置，不硬编码任何厂商地址。
type GB28181Adapter struct {
	device     *model.Device
	channel    string
	deviceID   string
	password   string
	baseURL    string
	playPath   string
	http       *http.Client
	go2rtc     *Go2RTCClient
}

// NewGB28181Adapter 构造 GB28181 适配器。
func NewGB28181Adapter(cfg model.DeviceConfig, client *http.Client, go2rtc *Go2RTCClient) *GB28181Adapter {
	playPath := cfg.MediaServerPlayPath
	if strings.TrimSpace(playPath) == "" {
		playPath = "/api/play"
	}
	return &GB28181Adapter{
		device:   newDevice(cfg),
		channel:  cfg.GB28181Channel,
		deviceID: cfg.GB28181DeviceID,
		password: cfg.GB28181Password,
		baseURL:  strings.TrimRight(cfg.MediaServerURL, "/"),
		playPath: playPath,
		http:     client,
		go2rtc:   go2rtc,
	}
}

// Device 返回统一设备模型。
func (a *GB28181Adapter) Device() *model.Device { return a.device }

// playResponse 兼容常见媒体服务器返回字段。
type playResponse struct {
	StreamURL string `json:"stream_url"`
	URL       string `json:"url"`
	Code      int    `json:"code"`
	Message   string `json:"message"`
}

// SourceURL 请求外部媒体服务器点流，返回其输出流地址。
func (a *GB28181Adapter) SourceURL(ctx context.Context) (string, error) {
	if a.baseURL == "" {
		return "", fmt.Errorf("外部媒体服务器地址未配置")
	}
	if strings.TrimSpace(a.channel) == "" {
		return "", fmt.Errorf("GB28181 通道标识未配置")
	}
	query := url.Values{}
	query.Set("channel", a.channel)
	if strings.TrimSpace(a.deviceID) != "" {
		query.Set("device_id", a.deviceID)
	}
	endpoint := a.baseURL + a.playPath + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", fmt.Errorf("构造媒体服务器点流请求失败: %w", err)
	}
	// 密码来自配置的 ${ENV_VAR} 占位符，仅通过内网请求头传递，不写日志、不进 URL。
	if strings.TrimSpace(a.password) != "" {
		req.Header.Set("X-GB28181-Password", a.password)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("调用媒体服务器点流失败: %w", err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("读取媒体服务器响应失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("媒体服务器返回状态码 %d", resp.StatusCode)
	}
	var result playResponse
	if err := json.Unmarshal(payload, &result); err != nil {
		return "", fmt.Errorf("解析媒体服务器响应失败: %w", err)
	}
	source := result.StreamURL
	if source == "" {
		source = result.URL
	}
	if source == "" {
		return "", fmt.Errorf("媒体服务器未返回可播放的流地址")
	}
	return source, nil
}

// StreamURL 请求外部媒体服务器点流，并将返回的源地址注册进 go2rtc。
func (a *GB28181Adapter) StreamURL(ctx context.Context) (string, error) {
	source, err := a.SourceURL(ctx)
	if err != nil {
		return "", err
	}
	if err := a.go2rtc.EnsureStream(ctx, a.device.ID, source); err != nil {
		return "", err
	}
	a.device.StreamURL = a.go2rtc.StreamURL(a.device.ID)
	return a.device.StreamURL, nil
}

// PTZ 不支持：GB28181 云台控制经 SIP PTZ 命令下发，由外部 SIP/媒体服务器负责。
// 平台侧不实现 SIP 栈，也不直接驱动执行器。
func (a *GB28181Adapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	return model.ErrUnsupported
}

// Audio 不支持：由外部媒体服务器按 GB28181 能力处理。
func (a *GB28181Adapter) Audio(ctx context.Context, on bool) error {
	return model.ErrUnsupported
}

// Talk 不支持：语音对讲由外部 SIP 服务器处理，平台默认关闭。
func (a *GB28181Adapter) Talk(ctx context.Context, on bool) error {
	return model.ErrUnsupported
}

// Events 不支持：GB28181 告警订阅由外部 SIP 服务器处理。
func (a *GB28181Adapter) Events(ctx context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}
