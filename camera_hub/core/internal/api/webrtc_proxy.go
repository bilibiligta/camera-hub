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

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// WebRTC 信令代理：浏览器无法直接访问 go2rtc 在服务器本机的地址（通常是 127.0.0.1:1984），
// 因此由 camera-hub 后端用受白名单约束的 HTTP 客户端，把浏览器的 SDP offer 转发给本地 go2rtc，
// 再把 SDP answer 原样回给浏览器。媒体流（RTP/ICE）仍是浏览器与 go2rtc 之间的 WebRTC 直连，
// 本代理只传递 SDP 文本，不承载、不落盘任何音视频数据。
//
// 安全边界：
//   - 仅使用注入的白名单 HTTP 客户端（hub.go2rtc.HTTP），不新建不受限出站通道；
//   - 流名由后端从设备 ID 和转码状态决定，不接受客户端传入的任意 src，避免越权播放其他流；
//   - 请求体限制大小，answer 限制大小，防止内存放大；
//   - 接口套 authRequired，只做视频接入，不驱动任何执行器。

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
		answer, err := direct.AnswerPreview(ctx, profile, offer)
		if errors.Is(err, model.ErrUnsupported) || errors.Is(err, model.ErrDisabled) {
			handleError(w, err)
			return
		}
		if err != nil || ctx.Err() != nil || len(answer) > maxSDP || len(bytes.TrimSpace(answer)) == 0 || s.hub.lookup(id) != adapter {
			recordDiagnostic("webrtc", "error", "独立媒体后端协商失败")
			writeError(w, http.StatusBadGateway, errors.New("独立媒体后端协商失败"))
			return
		}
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

	resp, err := client.Do(req)
	if err != nil {
		recordDiagnostic("webrtc", "error", "连接 go2rtc 失败: "+sanitizeStreamError(err))
		writeError(w, http.StatusBadGateway, fmt.Errorf("连接 go2rtc 失败：%s", sanitizeStreamError(err)))
		return
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxSDP+1))
	if err != nil || len(answer) > maxSDP {
		recordDiagnostic("webrtc", "error", "读取 go2rtc SDP answer 失败")
		writeError(w, http.StatusBadGateway, fmt.Errorf("读取 SDP answer 失败"))
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		recordDiagnostic("webrtc", "error", fmt.Sprintf("go2rtc HTTP %d", resp.StatusCode))
		writeError(w, http.StatusBadGateway,
			fmt.Errorf("go2rtc WebRTC 信令返回状态码 %d", resp.StatusCode))
		return
	}

	if len(bytes.TrimSpace(answer)) == 0 {
		recordDiagnostic("webrtc", "error", "go2rtc 返回空 SDP answer")
		writeError(w, http.StatusBadGateway, fmt.Errorf("go2rtc 未返回 SDP answer"))
		return
	}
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
		d.SubStreamURL = h.go2rtc.StreamURL(subStreamName(cfg.ID))
	}
	return d
}

// 只接受主、子两种预览选择。源地址只在服务器和本地中继之间传递。
// 每次建立新连接都重新登记内存流，媒体服务重启后无需修改设备配置。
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
