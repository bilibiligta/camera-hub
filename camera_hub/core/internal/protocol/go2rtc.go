package protocol

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Go2RTCClient 通过本地 go2rtc REST API 动态管理流。
// 平台不实现 RTSP/RTP 栈，只负责把协议适配器给出的源地址注册进 go2rtc。
// 注意：错误信息中不得携带 src（可能含账号），避免凭据进入日志。
type Go2RTCClient struct {
	BaseURL    string
	HTTP       *http.Client
	MemoryOnly bool
}

// EnsureStream 注册或更新一条流（幂等）。
//
// 关键：go2rtc 的流注册方法是 PUT，不是 POST。
// 官方较新版本与小米 PTZ fork 都是 PUT /api/streams?name=<流名>&src=<源地址>；
// POST /api/streams 在这些版本里只用于 dst 重定向，缺少 dst 会返回 400。
// 旧版 go2rtc（如 v1.11.0）用 POST 注册，故 PUT 失败（405/404）时回退 POST 以兼容。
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

	// HAOS 随附的 go2rtc 使用 PATCH 仅在内存注册，PUT 会把源和凭据写回配置。
	if c.MemoryOnly {
		status, err := c.doRegister(ctx, http.MethodPatch, endpoint)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("go2rtc 内存注册失败（状态码 %d）", status)
		}
		return nil
	}
	// 优先 PUT（当前部署的 PTZ fork 与新版官方 go2rtc 的要求）。
	status, err := c.doRegister(ctx, http.MethodPut, endpoint)
	// PUT 被服务端明确拒绝（方法不支持/路径不存在）→ 回退旧版 POST 注册。
	if err == nil && (status == http.StatusMethodNotAllowed || status == http.StatusNotFound) {
		postStatus, postErr := c.doRegister(ctx, http.MethodPost, endpoint)
		if postErr == nil && postStatus >= 200 && postStatus < 300 {
			return nil
		}
		if postErr != nil {
			return fmt.Errorf("调用 go2rtc 注册流失败: %w", postErr)
		}
		return fmt.Errorf("go2rtc 注册流失败（PUT %d / POST %d）", status, postStatus)
	}
	if err != nil {
		return fmt.Errorf("调用 go2rtc 注册流失败: %w", err)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("go2rtc 注册流返回状态码 %d", status)
	}
	return nil
}

// doRegister 执行单个注册请求，返回 (HTTP 状态码, 网络/构造错误)。
// 状态码 0 表示请求未发出（构造失败）。
func (c *Go2RTCClient) doRegister(ctx context.Context, method, endpoint string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return 0, fmt.Errorf("go2rtc 注册地址无效")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("无法连接本地媒体服务")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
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
	// go2rtc 删除流读的是 src 参数（此处 src 即流名）；同时带 name 兼容旧版。
	query.Set("src", name)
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

// RelayURL 供本地 FFmpeg 取流，进程参数不含摄像机源地址或凭据。
func (c *Go2RTCClient) RelayURL(name string) (string, error) {
	if c == nil {
		return "", fmt.Errorf("未配置媒体服务")
	}
	relay, err := url.Parse(c.BaseURL)
	if err != nil || relay.Hostname() == "" {
		return "", fmt.Errorf("无效的 go2rtc 地址")
	}
	return (&url.URL{Scheme: "rtsp", Host: net.JoinHostPort(relay.Hostname(), "8554"), Path: "/" + name}).String(), nil
}
