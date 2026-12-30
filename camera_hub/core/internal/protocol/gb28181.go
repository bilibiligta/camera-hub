package protocol

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/model"
)

// GBPlatform 由主程序注入。未填写外部媒体服务器时，通道由内置 SIP 平台管理。
type GBPlatform interface {
	SourceURL(context.Context, string) (string, error)
	PTZ(context.Context, string, model.PTZCommand) error
	Talk(context.Context, string, bool) error
	WriteTalkAudio(context.Context, string, []byte) error
}

type GB28181Adapter struct {
	*nativeMedia
	mu       sync.RWMutex
	platform GBPlatform
	device   *model.Device
	channel  string
	deviceID string
	password string
	baseURL  string
	playPath string
	http     *http.Client
}

// NewGB28181Adapter 构造 GB28181 适配器。
func NewGB28181Adapter(cfg model.DeviceConfig, client *http.Client, _ *Go2RTCClient) *GB28181Adapter {
	return newGB28181Adapter(cfg, nativeOptions{client: client})
}

func newGB28181Adapter(cfg model.DeviceConfig, opts nativeOptions) *GB28181Adapter {
	playPath := cfg.MediaServerPlayPath
	if strings.TrimSpace(playPath) == "" {
		playPath = "/api/play"
	}
	a := &GB28181Adapter{
		device:   newDevice(cfg),
		channel:  cfg.GB28181Channel,
		deviceID: cfg.GB28181DeviceID,
		password: cfg.GB28181Password,
		baseURL:  strings.TrimRight(cfg.MediaServerURL, "/"),
		playPath: playPath,
		http:     opts.deviceHTTP(),
	}
	a.nativeMedia = newNativeMedia(cfg, opts, a.source)
	a.nativeMedia.gb = a
	return a
}

// Device 返回统一设备模型。
func (a *GB28181Adapter) Device() *model.Device { return a.device }

// MatchesBroadcastChannel 将服务端广播权限限定在该内置国标适配器绑定的单一通道。
func (a *GB28181Adapter) MatchesBroadcastChannel(id string) bool {
	return id != "" && a.channel == id && a.baseURL == ""
}

// AlarmSubscription reads the platform response, independently of whether
// this camera has actually reported any recognized event.
func (a *GB28181Adapter) AlarmSubscription() (string, string) {
	if p, ok := a.local().(interface{ AlarmSubscription(string) (string, string) }); ok {
		return p.AlarmSubscription(a.channel)
	}
	return "idle", ""
}

func (a *GB28181Adapter) AlarmAcceptedAt() time.Time {
	if p, ok := a.local().(interface{ AlarmAcceptedAt(string) time.Time }); ok {
		return p.AlarmAcceptedAt(a.channel)
	}
	return time.Time{}
}

// playResponse 兼容常见媒体服务器返回字段。
type playResponse struct {
	StreamURL string `json:"stream_url"`
	URL       string `json:"url"`
	Code      int    `json:"code"`
	Message   string `json:"message"`
}

func (a *GB28181Adapter) SetPlatform(p GBPlatform) { a.mu.Lock(); a.platform = p; a.mu.Unlock() }
func (a *GB28181Adapter) local() GBPlatform {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.baseURL != "" {
		return nil
	}
	return a.platform
}
func (a *GB28181Adapter) source(ctx context.Context) (string, error) {
	if a.baseURL == "" {
		if p := a.local(); p != nil {
			return p.SourceURL(ctx, a.channel)
		}
		return "", fmt.Errorf("国标平台未启用或未就绪")
	}
	if a.http == nil {
		return "", model.ErrDisabled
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

func (a *GB28181Adapter) StreamURL(context.Context) (string, error) {
	return a.PreviewURL("main")
}

// RecordingSource 复用原生输入，由录像器选择是否保留音轨。
func (a *GB28181Adapter) RecordingSource(ctx context.Context, _ bool) (string, error) {
	return a.SourceURL(ctx)
}

func (a *GB28181Adapter) SourceURL(ctx context.Context) (string, error) {
	return a.MediaInput(ctx, "main")
}

func (a *GB28181Adapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	if p := a.local(); p != nil {
		return p.PTZ(ctx, a.channel, cmd)
	}
	return model.ErrUnsupported
}
func (a *GB28181Adapter) Audio(context.Context, bool) error { return model.ErrUnsupported }
func (a *GB28181Adapter) Talk(ctx context.Context, on bool) error {
	if p := a.local(); p != nil {
		return p.Talk(ctx, a.channel, on)
	}
	return model.ErrUnsupported
}
func (a *GB28181Adapter) WriteTalkAudio(ctx context.Context, alaw []byte) error {
	if p := a.local(); p != nil {
		return p.WriteTalkAudio(ctx, a.channel, alaw)
	}
	return model.ErrUnsupported
}

// 国标告警由 SIP 服务直接汇入 Hub。
func (a *GB28181Adapter) Events(context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}
