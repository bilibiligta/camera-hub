package protocol

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Go2RTCClient 通过本地 go2rtc REST API 动态管理流。
// 平台不实现 RTSP/RTP 栈，只负责把协议适配器给出的源地址注册进 go2rtc。
// 注意：错误信息中不得携带 src（可能含账号），避免凭据进入日志。
type Go2RTCClient struct {
	BaseURL string
	HTTP    *http.Client
}

// EnsureStream 注册或更新一条流（go2rtc 的 POST /api/streams 是幂等的）。
func (c *Go2RTCClient) EnsureStream(ctx context.Context, name, source string) error {
	if c == nil || strings.TrimSpace(c.BaseURL) == "" {
		return fmt.Errorf("go2rtc API 地址未配置")
	}
	if c.HTTP == nil {
		return fmt.Errorf("go2rtc HTTP 客户端未配置")
	}
	if strings.TrimSpace(name) == "" || strings.TrimSpace(source) == "" {
		return fmt.Errorf("流名称或源地址为空")
	}
	query := url.Values{}
	query.Set("name", name)
	query.Set("src", source)
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/api/streams?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return fmt.Errorf("构造 go2rtc 注册请求失败: %w", err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("调用 go2rtc 注册流失败: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("go2rtc 注册流返回状态码 %d", resp.StatusCode)
	}
	return nil
}

// DeleteStream 删除一条流。设备删除时调用，避免残留流占用资源。
func (c *Go2RTCClient) DeleteStream(ctx context.Context, name string) error {
	if c == nil || strings.TrimSpace(c.BaseURL) == "" {
		return nil
	}
	if c.HTTP == nil {
		return fmt.Errorf("go2rtc HTTP 客户端未配置")
	}
	query := url.Values{}
	query.Set("name", name)
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/api/streams?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return fmt.Errorf("构造 go2rtc 删除请求失败: %w", err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("调用 go2rtc 删除流失败: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("go2rtc 删除流返回状态码 %d", resp.StatusCode)
	}
	return nil
}

// StreamURL 返回平台侧 WebRTC 播放地址。
func (c *Go2RTCClient) StreamURL(name string) string {
	if c == nil {
		return ""
	}
	return strings.TrimRight(c.BaseURL, "/") + "/webrtc/" + url.PathEscape(name)
}
