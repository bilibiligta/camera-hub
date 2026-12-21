package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// TranscodeLimiter 限制同时启用的 H.265->H.264 转码路数。
// J3455 硬转码能力约 1–2 路，额度用尽后新流回退为不转码（H.265 直出），
// 避免 CPU 打满导致全部摄像头卡顿。
type TranscodeLimiter struct {
	previewMu sync.Mutex
	previews  map[string]time.Time
	slots     chan struct{}
}

// NewTranscodeLimiter 构造转码额度管理器。max <= 0 时视为 1。
func NewTranscodeLimiter(max int) *TranscodeLimiter {
	if max <= 0 {
		max = 1
	}
	return &TranscodeLimiter{slots: make(chan struct{}, max), previews: make(map[string]time.Time)}
}

// TryAcquire 尝试占用一个转码额度；额度用尽返回 false。
func (l *TranscodeLimiter) TryAcquire() bool {
	if l == nil {
		return false
	}
	select {
	case l.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

// Release 归还一个转码额度。
func (l *TranscodeLimiter) Release() {
	if l == nil {
		return
	}
	select {
	case <-l.slots:
	default:
	}
}

// Used 返回已占用额度，供状态接口展示。
func (l *TranscodeLimiter) Used() int {
	if l == nil {
		return 0
	}
	return len(l.slots)
}

// Preview 只在有播放请求时申请转码额度。转码始终读取注册过的内部流名，
// 录像、检测、云台和对讲使用原始通道。容量不足时先回收无人观看的通道。
func (l *TranscodeLimiter) Preview(ctx context.Context, client *Go2RTCClient, id string, bitrate ...string) (string, error) {
	return l.preview(ctx, client, id, false, bitrate...)
}

// 只允许由合法设备 ID 派生的内部源。低清和主流共享同一设备的转码额度。
func (l *TranscodeLimiter) preview(ctx context.Context, client *Go2RTCClient, id string, onvifLow bool, bitrate ...string) (string, error) {
	if !streamIDPattern.MatchString(id) {
		return "", errors.New("无法识别预览通道")
	}
	source := id
	if onvifLow {
		source = onvifLowStreamName(id)
	}
	if l == nil {
		return source, nil
	}
	if client == nil || client.HTTP == nil {
		return "", errors.New("未配置预览媒体服务")
	}
	// 只以当前中继的响应为准，不能把重定向后的 404 当作旧通道已消失。
	relay, httpClient := *client, *client.HTTP
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	relay.HTTP = &httpClient
	l.previewMu.Lock()
	defer l.previewMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name := ".camera-hub-h264-" + id
	_, registered := l.previews[name]
	if !registered && !l.TryAcquire() {
		var reused bool
		for old, since := range l.previews {
			// 首次协商期间消费者可能尚未出现在中继快照中。
			if time.Since(since) < 25*time.Second || !relay.reclaimPreview(ctx, old) {
				continue
			}
			delete(l.previews, old)
			reused = true
			break
		}
		if !reused {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return source, nil
		}
	}
	spec := "ffmpeg:" + source + "#video=h264#audio=opus"
	if os.Getenv("CAMERA_HUB_PREVIEW_VAAPI") == "1" {
		spec += "#hardware=vaapi"
	}
	if len(bitrate) > 0 && len(bitrate[0]) == 1 && bitrate[0] >= "1" && bitrate[0] <= "8" {
		spec += "#bitrate=" + bitrate[0] + "M"
	}
	if err := relay.EnsureStream(ctx, name, spec); err != nil {
		if !registered {
			l.Release()
		}
		return "", err
	}
	l.previews[name] = time.Now()
	return name, nil
}

// 已确认空闲时同步注销转码别名，避免旧地址再次触发转码并超出并发上限。
// 部分 go2rtc 版本在删除内存流后还会尝试更新配置，只读配置下可能返回 400。
// 此时以重新查询到的 404 为准。所有操作共享同一超时。
func (c *Go2RTCClient) reclaimPreview(ctx context.Context, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	missing, idle := c.previewState(ctx, name)
	if !idle {
		return missing
	}
	if err := c.DeleteStream(ctx, name); err == nil {
		return true
	}
	missing, _ = c.previewState(ctx, name)
	return missing
}

// 查询失败或未提供 consumers 字段时保留原通道。中继可能将从未有过
// 观看者的通道序列化为 null，已断开的通道则为 []。
func (c *Go2RTCClient) previewState(ctx context.Context, name string) (missing, idle bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/api/streams?src="+url.QueryEscape(name), nil)
	if err != nil {
		return false, false
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode == http.StatusNotFound, false
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var info struct{ Consumers json.RawMessage }
	if err != nil || len(data) > limit || json.Unmarshal(data, &info) != nil {
		return false, false
	}
	var consumers []json.RawMessage
	return false, json.Unmarshal(info.Consumers, &consumers) == nil && len(consumers) == 0
}

// DropPreview 只释放当前仍归此设备持有的额度，返回是否还需要从中继删除别名。
func (l *TranscodeLimiter) DropPreview(id string) bool {
	if l == nil {
		return false
	}
	l.previewMu.Lock()
	defer l.previewMu.Unlock()
	name := ".camera-hub-h264-" + id
	if _, ok := l.previews[name]; ok {
		delete(l.previews, name)
		l.Release()
		return true
	}
	return false
}
