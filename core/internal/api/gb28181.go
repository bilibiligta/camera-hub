package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/gb28181"
	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// GB28181Service 是 REST 层对国标服务的最小依赖。
// 只包含只读快照与"点流"能力；没有任何控制设备执行器的方法。
type GB28181Service interface {
	Devices() []gb28181.DeviceView
	Status() gb28181.StatusView
	Play(ctx context.Context, channelID string) (string, error)
}

// SetGB28181 注入国标服务。未配置时保持 nil，相关接口返回 404。
func (s *Server) SetGB28181(service GB28181Service) {
	s.gb28181 = service
	if s.hub == nil {
		return
	}
	p, _ := service.(protocol.GBPlatform)
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	s.hub.gbPlatform = p
	for _, a := range s.hub.adapters {
		if gb, ok := a.(*protocol.GB28181Adapter); ok {
			gb.SetPlatform(p)
		}
	}
}

// handleGB28181Devices 返回已注册国标设备及其目录快照。
func (s *Server) handleGB28181Devices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, model.ErrUnsupported)
		return
	}
	if s.gb28181 == nil {
		handleError(w, model.ErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, s.gb28181.Devices())
}

// handleGB28181Status 返回国标服务状态（不含任何凭据）。
func (s *Server) handleGB28181Status(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, model.ErrUnsupported)
		return
	}
	if s.gb28181 == nil {
		handleError(w, model.ErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, s.gb28181.Status())
}

// handleGB28181Play 将国标目录预览接到内置媒体会话。
// 安全约束：仅建立视频播放会话；需要管理员人工会话，不接受设备或算法事件触发。
func (s *Server) handleGB28181Play(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, model.ErrUnsupported)
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	if s.gb28181 == nil {
		handleError(w, model.ErrNotFound)
		return
	}
	// 同时兼容 /channels/{id} 与 /channels/{id}/play 两种写法。
	channelID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/gb28181/channels/"), "/")
	signal := strings.HasSuffix(channelID, "/webrtc")
	if signal {
		channelID = strings.TrimSuffix(channelID, "/webrtc")
	} else {
		channelID = strings.TrimSuffix(channelID, "/play")
	}
	if channelID == "" || strings.Contains(channelID, "/") {
		handleError(w, model.ErrNotFound)
		return
	}
	if signal {
		offer := readPreviewOffer(w, r)
		if offer == nil {
			return
		}
		provider, ok := s.gb28181.(protocol.GBMediaProvider)
		if !ok {
			handleError(w, model.ErrUnsupported)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 22*time.Second)
		defer cancel()
		stream, err := s.hub.gbPreview.Open(ctx, channelID, func(ctx context.Context) (*media.Input, error) {
			return provider.OpenNative(ctx, channelID)
		})
		if err != nil {
			writeError(w, http.StatusBadGateway, errors.New("国标点流或关键帧接收失败"))
			return
		}
		answer, err := stream.Answer(ctx, offer, media.PreviewOptions{Limiter: s.hub.transcodeLimiter})
		if err != nil || len(answer) == 0 || len(answer) > maxSDP {
			writeError(w, http.StatusBadGateway, errors.New("国标预览协商失败"))
			return
		}
		diagnostics.RecordAction(diagnostics.ActionPreview)
		writePreviewAnswer(w, answer)
		return
	}
	url, err := s.gb28181.Play(r.Context(), channelID)
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "url": url})
}
