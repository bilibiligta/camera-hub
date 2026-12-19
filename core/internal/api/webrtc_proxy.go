package api

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// WebRTC 信令代理：浏览器无法直接访问 go2rtc 在服务器本机的地址（通常是 127.0.0.1:1984），
// 因此由 camera-hub 后端用受白名单约束的 HTTP 客户端，把浏览器的 SDP offer 转发给本地 go2rtc，
// 再把 SDP answer 原样回给浏览器。媒体流（RTP/ICE）仍是浏览器与 go2rtc 之间的 WebRTC 直连，
// 本代理只传递 SDP 文本，不承载、不落盘任何音视频数据。
//
// 安全边界：
//   - 仅使用注入的白名单 HTTP 客户端（hub.go2rtc.HTTP），不新建不受限出站通道；
//   - 流名使用设备 ID（内部标识），不接受客户端传入的任意 src，避免越权播放其他流；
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

	device, err := s.hub.Device(id)
	if err != nil {
		handleError(w, err)
		return
	}

	// 流尚未注册时，按需注册一次（例如 go2rtc 在设备添加后才启动）。
	if !device.StreamReady {
		if _, err := s.hub.RefreshStream(r.Context(), id); err != nil {
			writeError(w, http.StatusServiceUnavailable,
				fmt.Errorf("流未就绪，无法建立实时画面：%s", sanitizeStreamError(err)))
			return
		}
		device, _ = s.hub.Device(id)
	}

	if s.hub.go2rtc == nil || s.hub.go2rtc.HTTP == nil || s.hub.go2rtc.BaseURL == "" {
		writeError(w, http.StatusServiceUnavailable, fmt.Errorf("go2rtc 未配置"))
		return
	}
	client := s.hub.go2rtc.HTTP
	baseURL := s.hub.go2rtc.BaseURL

	// 读取 SDP offer（限 512KB）。
	const maxSDP = 512 * 1024
	offer, err := io.ReadAll(io.LimitReader(r.Body, maxSDP))
	if err != nil || len(bytes.TrimSpace(offer)) == 0 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("SDP offer 为空"))
		return
	}

	endpoint := strings.TrimRight(baseURL, "/") + "/api/webrtc?src=" + url.QueryEscape(device.ID)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(offer))
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("构造 WebRTC 信令请求失败"))
		return
	}
	req.Header.Set("Content-Type", "application/sdp")
	req.Header.Set("Accept", "application/sdp")

	resp, err := client.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("连接 go2rtc 失败：%s", sanitizeStreamError(err)))
		return
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxSDP))
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("读取 SDP answer 失败"))
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeError(w, http.StatusBadGateway,
			fmt.Errorf("go2rtc WebRTC 信令返回状态码 %d", resp.StatusCode))
		return
	}

	w.Header().Set("Content-Type", "application/sdp")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer)
}
