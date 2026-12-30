package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// A device login failure must never sign a user out of Camera Hub.
func writeMediaFailure(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, model.ErrInvalidCredentials), errors.Is(err, model.ErrUnauthorized):
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "device_auth", "error": "摄像头认证失败，请检查设备账号和权限"})
	case errors.Is(err, media.ErrBudget):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "transcode_busy", "error": "兼容转码已满，请尝试子码流"})
	case errors.Is(err, media.ErrFormat):
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "media_format", "error": "设备媒体格式无法播放，请检查编码设置"})
	default:
		writeError(w, http.StatusBadGateway, errors.New(fallback))
	}
}

func writeArchiveError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, model.ErrNotFound):
		handleError(w, model.ErrNotFound)
	case errors.Is(err, model.ErrUnsupported):
		handleError(w, model.ErrUnsupported)
	default:
		writeMediaFailure(w, err, "设备录像访问失败，请检查 ONVIF 回放服务和编码")
	}
}

// 原生适配器在平台内处理收取型 WebRTC 信令和媒体。小米保留本地中继代理。
// 仅接受平台可见的设备与主子流，禁止客户端指定任意媒体地址。
// handleWebRTCSignal 处理 POST /api/v1/devices/{id}/webrtc。
// 请求体为浏览器生成的 SDP offer（原始文本或 application/sdp），
// 成功返回 200 + SDP answer（Content-Type: application/sdp）。
func (s *Server) handleWebRTCSignal(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}

	profile := r.URL.Query().Get("profile")
	if profile == "" {
		profile = "main"
	}
	if profile != "main" && profile != "sub" {
		handleError(w, model.ErrUnsupported)
		return
	}
	adapter := s.hub.lookup(id)
	if direct, ok := adapter.(protocol.PreviewSignaler); ok {
		offer := readPreviewOffer(w, r)
		if offer == nil {
			return
		}
		if s.hub.lookup(id) != adapter {
			handleError(w, model.ErrDisabled)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 22*time.Second)
		defer cancel()
		start := time.Now()
		answer, err := direct.AnswerPreview(ctx, profile, offer)
		if errors.Is(err, model.ErrUnsupported) || errors.Is(err, model.ErrDisabled) {
			diagnostics.RecordStage(diagnostics.WebRTCNative, start, err)
			handleError(w, err)
			return
		}
		if err != nil || ctx.Err() != nil || len(answer) > maxSDP || len(bytes.TrimSpace(answer)) == 0 || s.hub.lookup(id) != adapter {
			diagnostics.RecordStage(diagnostics.WebRTCNative, start, errors.Join(err, ctx.Err(), media.ErrSource))
			writeMediaFailure(w, err, "独立媒体后端协商失败")
			return
		}
		s.hub.mu.Lock()
		if d := s.hub.devices[id]; d != nil && s.hub.adapters[id] == adapter {
			d.StreamReady = true
			d.StreamError = ""
		}
		s.hub.mu.Unlock()
		if profile == "main" {
			s.hub.editMu.RLock()
			if s.hub.lookup(id) == adapter {
				s.hub.keepWarm(id, true)
			}
			s.hub.editMu.RUnlock()
		}
		diagnostics.RecordStage(diagnostics.WebRTCNative, start, nil)
		diagnostics.RecordAction(diagnostics.ActionPreview)
		writePreviewAnswer(w, answer)
		return
	}
	name, _, err := s.hub.previewStream(r.Context(), id, profile)
	if err != nil {
		recordDiagnostic("webrtc", "error", sanitizeStreamError(err))
		if errors.Is(err, model.ErrDisabled) || errors.Is(err, model.ErrNotFound) || errors.Is(err, model.ErrUnsupported) {
			handleError(w, err)
		} else {
			writeError(w, http.StatusServiceUnavailable, err)
		}
		return
	}
	s.signalStream(w, r, name)
}

func (s *Server) signalStream(w http.ResponseWriter, r *http.Request, name string) {
	if s.hub.go2rtc == nil || s.hub.go2rtc.HTTP == nil || s.hub.go2rtc.BaseURL == "" {
		writeError(w, http.StatusServiceUnavailable, fmt.Errorf("go2rtc 未配置"))
		return
	}
	// 冷启动时中继可能要等待摄像机的关键帧和转码器就绪。仅延长本次
	// 信令的时间，保留原 Transport、出站限制和上游请求的取消信号。
	client := *s.hub.go2rtc.HTTP
	client.Timeout = 22 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	baseURL := s.hub.go2rtc.BaseURL

	offer := readPreviewOffer(w, r)
	if offer == nil {
		return
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/webrtc?src=" + url.QueryEscape(name)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(offer))
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("构造 WebRTC 信令请求失败"))
		return
	}
	req.Header.Set("Content-Type", "application/sdp")
	req.Header.Set("Accept", "application/sdp")

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		diagnostics.RecordStage(diagnostics.WebRTCRelay, start, err)
		writeError(w, http.StatusBadGateway, fmt.Errorf("连接 go2rtc 失败：%s", sanitizeStreamError(err)))
		return
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxSDP+1))
	if err != nil || len(answer) > maxSDP {
		diagnostics.RecordStage(diagnostics.WebRTCRelay, start, errors.Join(err, media.ErrSource))
		recordDiagnostic("webrtc", "error", "读取 go2rtc SDP answer 失败")
		writeError(w, http.StatusBadGateway, fmt.Errorf("读取 SDP answer 失败"))
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		diagnostics.RecordStage(diagnostics.WebRTCRelay, start, media.ErrSource)
		recordDiagnostic("webrtc", "error", fmt.Sprintf("go2rtc HTTP %d", resp.StatusCode))
		writeError(w, http.StatusBadGateway,
			fmt.Errorf("go2rtc WebRTC 信令返回状态码 %d", resp.StatusCode))
		return
	}

	if len(bytes.TrimSpace(answer)) == 0 {
		diagnostics.RecordStage(diagnostics.WebRTCRelay, start, media.ErrSource)
		recordDiagnostic("webrtc", "error", "go2rtc 返回空 SDP answer")
		writeError(w, http.StatusBadGateway, fmt.Errorf("go2rtc 未返回 SDP answer"))
		return
	}
	diagnostics.RecordStage(diagnostics.WebRTCRelay, start, nil)
	diagnostics.RecordAction(diagnostics.ActionPreview)
	writePreviewAnswer(w, answer)
}

const maxSDP = 512 * 1024

func readPreviewOffer(w http.ResponseWriter, r *http.Request) []byte {
	// 读取 SDP offer（限 512KB）。

	offer, err := io.ReadAll(io.LimitReader(r.Body, maxSDP+1))
	if err != nil || len(offer) > maxSDP || len(bytes.TrimSpace(offer)) == 0 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("SDP offer 为空"))
		return nil
	}

	// 预览只接收。设备对讲必须通过限时的人工会话上传。
	if !receiveOnlyOffer(string(offer)) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("预览仅允许接收音视频"))
		return nil
	}

	return offer
}

func writePreviewAnswer(w http.ResponseWriter, answer []byte) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/sdp")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer)
}

func receiveOnlyOffer(sdp string) bool {
	direction := ""
	media := false
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimSpace(strings.ToLower(line))
		if strings.HasPrefix(line, "m=") {
			if media && direction == "" {
				return false
			}
			if !strings.HasPrefix(line, "m=video ") && !strings.HasPrefix(line, "m=audio ") {
				return false
			}
			media = true
			direction = ""
		}
		switch line {
		case "a=sendrecv", "a=sendonly":
			return false
		case "a=recvonly", "a=inactive":
			direction = line
		}
	}
	return !media || direction != ""
}

func subStreamName(id string) string { return ".camera-hub-sub-" + id }

func (h *Hub) deviceView(a protocol.Adapter, cfg model.DeviceConfig) model.Device {
	d := *a.Device()
	if protocol.RTSPWithCredentials(cfg.SubStreamURL, "", "") != "" {
		if native, ok := a.(protocol.NativeProvider); ok {
			d.SubStreamURL, _ = native.PreviewURL("sub")
		} else if h.go2rtc != nil {
			d.SubStreamURL = h.go2rtc.StreamURL(subStreamName(cfg.ID))
		}
	}
	return d
}

// 主、子预览的外部入口只包含平台标识。实际设备源由适配器独立解析。
func (h *Hub) previewStream(ctx context.Context, id, profile string) (string, string, error) {
	h.editMu.RLock()
	defer h.editMu.RUnlock()
	h.mu.RLock()
	cfg, ok := h.configs[id]
	a := h.adapters[id]
	h.mu.RUnlock()
	if !ok || a == nil {
		return "", "", model.ErrNotFound
	}
	if !cfg.Enabled {
		return "", "", model.ErrDisabled
	}
	if native, ok := a.(protocol.NativeProvider); ok {
		if profile == "" {
			profile = "main"
		}
		u, err := native.PreviewURL(profile)
		return id, u, err
	}
	if profile == "sub" {
		user, pass := cfg.Username, cfg.Password
		if cfg.ONVIFVideo == "rtsp" {
			user, pass = "", ""
		}
		src := protocol.RTSPWithCredentials(cfg.SubStreamURL, user, pass)
		if src == "" {
			return "", "", fmt.Errorf("%w: 未配置有效的 RTSP 子码流", model.ErrUnsupported)
		}
		name := subStreamName(id)
		if err := h.go2rtc.EnsureStream(ctx, name, src); err != nil {
			return "", "", errors.New(sanitizeStreamError(err))
		}
		return name, h.go2rtc.StreamURL(name), nil
	}
	if profile != "" && profile != "main" {
		return "", "", model.ErrUnsupported
	}
	u, err := h.refreshStream(ctx, id, true)
	if err != nil {
		return "", "", err
	}
	h.keepWarm(id, true)
	if preview, ok := a.(interface{ PreviewStreamName() string }); ok {
		id = preview.PreviewStreamName()
	} else if cfg.TranscodeH264 && h.transcode.Enabled {
		id, err = h.transcodeLimiter.Preview(ctx, h.go2rtc, id, cfg.PreviewBitrate)
		if err != nil {
			return "", "", errors.New(sanitizeStreamError(err))
		}
		u = h.go2rtc.StreamURL(id)
	}
	return id, u, nil
}
