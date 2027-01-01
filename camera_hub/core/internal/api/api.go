package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	"sync/atomic"
)

// Server 提供 REST API 与 Web UI 静态资源。
// 所有 /api/v1 接口强制鉴权；所有写操作额外要求管理员角色与人工会话上下文。
type Server struct {
	httpViewers  atomic.Int32
	archiveFrame atomic.Bool
	snapshots    snapshotCache
	gbPrefs      *gbPreferences
	discovering  atomic.Bool
	speaking     atomic.Bool
	hub          *Hub
	auth         *Authenticator
	staticDir    string
	// xiaomiPTZ 是小米云台代理；执行器只在人工会话下动作，复用与 PTZController 相同的安全约束。
	xiaomiPTZ *XiaomiPTZProxy
	// embedTokens 管理外部自动化（HA 等）使用的专用嵌入令牌。
	// 管理接口走管理员会话鉴权，受限接口走令牌自身鉴权，二者互不混用。
	embedTokens *EmbedTokenManager
	// gb28181 是可选的国标平台服务；默认 nil 时相关接口返回 404。
	gb28181 GB28181Service
	// broadcastMedia 是广播音频文件库；broadcastTasks 是广播任务记录。
	// 两者只做存储与记录，不驱动任何执行器，因此不构成新的动作入口。
	broadcastMedia *broadcastMediaStore
	broadcastTasks *broadcastTaskStore
}

// NewServer 构造 HTTP 服务。
func NewServer(hub *Hub, auth *Authenticator, staticDir string) *Server {
	dataDir := broadcastDataDir(hub.config)
	return &Server{
		hub:            hub,
		auth:           auth,
		staticDir:      staticDir,
		xiaomiPTZ:      hub.xiaomiPTZ,
		broadcastMedia: newBroadcastMediaStore(dataDir),
		broadcastTasks: newBroadcastTaskStore(dataDir),
	}
}

// SetEmbedTokens 注入嵌入令牌管理器。由 main 在加载配置后调用；
// 未注入时所有 /api/v1/embed/** 接口返回 503，绝不降级为"无鉴权放行"。
func (s *Server) SetEmbedTokens(manager *EmbedTokenManager) {
	s.embedTokens = manager
}

// Handler 返回路由处理器。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/setup", s.handleSetup)
	mux.HandleFunc("/api/v1/devices", s.authRequired(s.handleDevices))
	mux.HandleFunc("/api/v1/diagnostics", s.authRequired(s.handleDiagnostics))
	mux.HandleFunc("/api/v1/local-models", s.authRequired(s.handleLocalModels))
	mux.HandleFunc("/api/v1/devices/", s.authRequired(s.handleDevice))
	mux.HandleFunc("/api/v1/ptz/", s.authRequired(s.handlePTZ))
	// 小米云台兼容入口；前端主路径仍走 /api/v1/devices/{id}/ptz（在 handleDevicePTZ 内分发）。
	mux.HandleFunc("/api/v1/onvif/discover", s.authRequired(s.handleDiscovery))
	mux.HandleFunc("/api/v1/xiaomi/ptz", s.authRequired(s.handleXiaomiPTZ))
	// 小米登录向导：账号密码只在内存中转给本地 go2rtc，不落盘、不写日志。
	mux.HandleFunc("/api/v1/xiaomi/login", s.authRequired(s.handleXiaomiLogin))
	mux.HandleFunc("/api/v1/xiaomi/accounts", s.authRequired(s.handleXiaomiAccounts))
	mux.HandleFunc("/api/v1/xiaomi/devices", s.authRequired(s.handleXiaomiDevices))
	mux.HandleFunc("/api/v1/audio/", s.authRequired(s.handleAudio))
	mux.HandleFunc("/api/v1/audio", s.authRequired(s.handleAudioAlias))
	mux.HandleFunc("/api/v1/broadcast/speaker/", s.authRequired(s.handleSpeakerVolume))
	mux.HandleFunc("/api/v1/face-gallery", s.authRequired(s.handleFaceGallery))
	mux.HandleFunc("/api/v1/event-media", s.authRequired(s.handleEventMedia))
	mux.HandleFunc("/api/v1/broadcast/speech", s.authRequired(s.handleSpeech))
	// 广播媒体库与任务记录：只存文件与状态；播送动作仍由持人工会话的前端发起。
	mux.HandleFunc("/api/v1/broadcast/media", s.authRequired(s.handleBroadcastMedia))
	mux.HandleFunc("/api/v1/broadcast/media/", s.authRequired(s.handleBroadcastMediaItem))
	mux.HandleFunc("/api/v1/broadcast/tasks", s.authRequired(s.handleBroadcastTasks))
	mux.HandleFunc("/api/v1/broadcast/tasks/", s.authRequired(s.handleBroadcastTaskItem))
	mux.HandleFunc("/api/v1/talk/", s.authRequired(s.handleTalk))
	mux.HandleFunc("/api/v1/talk", s.authRequired(s.handleTalkAlias))
	mux.HandleFunc("/api/v1/record/", s.authRequired(s.handleRecord))
	mux.HandleFunc("/api/v1/recordings", s.authRequired(s.handleRecordings))
	mux.HandleFunc("/api/v1/recordings/", s.authRequired(s.handleRecordingDelete))
	mux.HandleFunc("/api/v1/events", s.authRequired(s.handleEvents))
	mux.HandleFunc("/api/v1/events/list", s.authRequired(s.handleEventList))
	mux.HandleFunc("/api/v1/events/rules", s.authRequired(s.handleEventRules))
	mux.HandleFunc("/api/v1/settings", s.authRequired(s.handleSettings))
	mux.HandleFunc("/api/v1/auth/session", s.handleAuthSession)
	mux.HandleFunc("/api/v1/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("/api/v1/auth/password", s.authRequired(s.handleChangePassword))
	mux.HandleFunc("/api/v1/safety/status", s.authRequired(s.handleSafetyStatus))
	mux.HandleFunc("/api/v1/safety/stop", s.authRequired(s.handleSafetyStop))
	mux.HandleFunc("/api/v1/safety/restore", s.authRequired(s.handleSafetyRestore))
	mux.HandleFunc("/api/v1/safety", s.authRequired(s.handleSafety))
	mux.HandleFunc("/api/v1/algorithms", s.authRequired(s.handleAlgorithms))
	// 国标平台端只读快照与点流接口。点流只创建视频会话，不驱动任何执行器。
	mux.HandleFunc("/api/v1/gb28181/devices", s.authRequired(s.handleGB28181Devices))
	mux.HandleFunc("/api/v1/gb28181/config", s.authRequired(s.gbConfig))
	mux.HandleFunc("/api/v1/gb28181/status", s.authRequired(s.handleGB28181Status))
	mux.HandleFunc("/api/v1/gb28181/channels/", s.authRequired(s.handleGB28181Play))
	// 嵌入令牌接口：/api/v1/embed/** 一律不使用 authRequired 全局包装。
	// 管理接口内部自行 requireAdmin（真人会话），受限接口内部自行校验 Bearer 令牌 + IP + feature + 设备范围。
	mux.HandleFunc("/api/v1/embed/tokens", s.authRequired(s.handleEmbedTokens))
	mux.HandleFunc("/api/v1/embed/tokens/", s.authRequired(s.handleEmbedTokenDelete))
	mux.HandleFunc("/api/v1/embed/devices", s.handleEmbedDevices)
	mux.HandleFunc("/api/v1/embed/algorithms", s.handleEmbedAlgorithms)
	mux.HandleFunc("/api/v1/embed/status", s.handleEmbedStatus)
	mux.HandleFunc("/api/v1/embed/devices/", s.handleEmbedDevice)
	mux.HandleFunc("/api/v1/embed/events", s.handleEmbedEvents)
	mux.HandleFunc("/api/v1/", s.authRequired(s.handleNotFound))
	mux.HandleFunc("/", s.handleStatic)
	return mux
}

// authRequired 强制鉴权，并把已鉴权用户包装为人工会话上下文。
// 自动化与算法事件路径不经过本中间件，因此拿不到人工会话，无法驱动执行器。
func (s *Server) authRequired(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.auth.FirstRun() {
			writeError(w, http.StatusServiceUnavailable, model.ErrFirstRun)
			return
		}
		userID, role, err := s.auth.Authenticate(r.Header.Get("Authorization"))
		if err != nil {
			writeError(w, http.StatusUnauthorized, err)
			return
		}
		if role == model.RoleEvent && (r.Method != http.MethodGet || (r.URL.Path != "/api/v1/events/list" && r.URL.Path != "/api/v1/events")) {
			writeError(w, http.StatusForbidden, model.ErrUnauthorized)
			return
		}
		ctx := control.WithAuthenticatedSession(r.Context(), userID, role, bearerToken(r.Header.Get("Authorization")))
		next(w, r.WithContext(ctx))
	}
}

// requireAdmin 检查写操作的管理员角色。
func requireAdmin(r *http.Request) error {
	session, err := control.RequireHumanSession(r.Context())
	if err != nil {
		return err
	}
	if session.Role != model.RoleAdmin {
		return model.ErrUnauthorized
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func statusForError(err error) int {
	switch {
	case errors.Is(err, model.ErrUnauthorized), errors.Is(err, model.ErrInvalidCredentials):
		return http.StatusUnauthorized
	case errors.Is(err, model.ErrAccountLocked):
		return http.StatusTooManyRequests
	case errors.Is(err, model.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, model.ErrDisabled):
		return http.StatusForbidden
	case errors.Is(err, model.ErrConflict):
		return http.StatusConflict
	case errors.Is(err, model.ErrRateLimited):
		return http.StatusTooManyRequests
	case errors.Is(err, model.ErrUnsupported):
		return http.StatusBadRequest
	case errors.Is(err, model.ErrFirstRun):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func handleError(w http.ResponseWriter, err error) {
	writeError(w, statusForError(err), err)
}

func decodeJSON(r *http.Request, target interface{}) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("请求体格式错误: %w", err)
	}
	return nil
}

// handleSetup 首次启动时设置管理员账号（用户名+密码），无默认口令。
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	if !s.auth.FirstRun() {
		writeError(w, http.StatusForbidden, fmt.Errorf("管理员账号已设置"))
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		handleError(w, err)
		return
	}
	if err := s.auth.Setup(body.Username, body.Password); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "configured"})
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, model.ErrNotFound)
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.hub.Devices())
	case http.MethodPost:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		var payload devicePayload
		if err := decodeJSON(r, &payload); err != nil {
			handleError(w, err)
			return
		}
		if strings.TrimSpace(payload.ID) == "" {
			payload.ID = fmt.Sprintf("dev-%d", time.Now().UnixNano())
		}
		if err := s.hub.AddDevice(r.Context(), payload.toConfig(true)); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"status": "created"})
	default:
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET/POST"))
	}
}

func (s *Server) handleDevice(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/devices/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		handleError(w, model.ErrNotFound)
		return
	}
	id := parts[0]
	if len(parts) == 2 {
		switch parts[1] {
		case "archive":
			if r.Method != http.MethodGet {
				writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
				return
			}
			if err := requireAdmin(r); err != nil {
				handleError(w, err)
				return
			}
			adapter := s.hub.lookup(id)
			if adapter == nil {
				handleError(w, model.ErrNotFound)
				return
			}
			reader, ok := adapter.(protocol.ArchiveReader)
			if !ok {
				handleError(w, model.ErrUnsupported)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			defer cancel()
			index, err := reader.DeviceArchive(ctx)
			if err != nil {
				writeArchiveError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, index)
			return
		case "archive-play":
			if r.Method != http.MethodGet && r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET 或 POST"))
				return
			}
			if err := requireAdmin(r); err != nil {
				handleError(w, err)
				return
			}
			adapter := s.hub.lookup(id)
			reader, ok := adapter.(protocol.ArchiveReplayReader)
			if !ok {
				handleError(w, model.ErrUnsupported)
				return
			}
			query, parseErr := url.ParseQuery(r.URL.RawQuery)
			index, err := strconv.Atoi(query.Get("index"))
			if parseErr != nil || len(query["index"]) != 1 || err != nil || index < 1 || index > 8 {
				handleError(w, model.ErrUnsupported)
				return
			}
			var start time.Time
			if values, specified := query["start"]; specified {
				start, err = time.Parse(time.RFC3339Nano, values[0])
				if r.Method != http.MethodPost || len(values) != 1 || err != nil || start.IsZero() || start.UTC().Year() < 1 || start.UTC().Year() > 9999 {
					writeError(w, http.StatusBadRequest, errors.New("回放起点需在 POST 请求中指定一个带时区的时间"))
					return
				}
			}
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			if r.Method == http.MethodPost {
				offer := readPreviewOffer(w, r)
				if offer == nil {
					return
				}
				var result []byte
				if !start.IsZero() {
					archive, ok := reader.(interface {
						AnswerArchiveAt(context.Context, int, []byte, time.Time) ([]byte, error)
					})
					if !ok {
						handleError(w, model.ErrUnsupported)
						return
					}
					result, err = archive.AnswerArchiveAt(ctx, index, offer, start.UTC())
				} else if archive, ok := reader.(interface {
					AnswerArchive(context.Context, int, []byte) ([]byte, error)
				}); ok {
					result, err = archive.AnswerArchive(ctx, index, offer)
				} else {
					handleError(w, model.ErrUnsupported)
					return
				}
				if err != nil {
					writeArchiveError(w, err)
					return
				}
				if ctx.Err() != nil || len(result) == 0 || len(result) > maxSDP || s.hub.lookup(id) != adapter {
					writeError(w, http.StatusBadGateway, fmt.Errorf("设备录像回放协商失败，请检查 ONVIF Replay 和编码"))
					return
				}
				diagnostics.RecordAction(diagnostics.ActionPlayback)
				writePreviewAnswer(w, result)
				return
			}
			url, err := reader.ReplayArchive(ctx, index)
			if err != nil {
				writeArchiveError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]string{"url": url})
			return
		case "stream":
			if r.Method != http.MethodGet {
				writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
				return
			}
			s.handleStream(w, r, id)
			return
		case "ptz":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
				return
			}
			s.handleDevicePTZ(w, r, id)
			return
		case "http-preview":
			s.handleHTTPPreview(w, r, id)
			return
		case "webrtc":
			// WebRTC SDP 信令代理：浏览器无法直连服务器本机 go2rtc，由后端转发。
			// 只做视频接入，不驱动执行器。
			s.handleWebRTCSignal(w, r, id)
			return
		}
	}
	if len(parts) != 1 {
		handleError(w, model.ErrNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		device, err := s.hub.Device(id)
		if err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, device)
	case http.MethodPut:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		var payload devicePayload
		if err := decodeJSON(r, &payload); err != nil {
			handleError(w, err)
			return
		}
		// 路径 id 为权威；凭据字段留空表示保留原值（由 Hub.UpdateDevice 合并）。
		payload.ID = id
		if err := s.hub.updateDevice(r.Context(), id, payload.toConfig(false), payload.ONVIFLowPreview.present); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
	case http.MethodDelete:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		if err := s.hub.DeleteDevice(r.Context(), id); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	default:
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET/PUT/DELETE"))
	}
}

// handleStream 提供前端约定的 GET /api/v1/devices/{id}/stream?profile=main|sub。
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request, id string) {
	profile := r.URL.Query().Get("profile")
	if profile == "" {
		profile = "main"
	}
	if profile == "main" {
		if d, err := s.hub.Device(id); err == nil && d.Enabled && d.Protocol != model.ProtocolGB28181 && !d.TranscodeH264 && !d.ONVIFLowPreview && d.StreamReady && d.StreamURL != "" {
			writeJSON(w, http.StatusOK, map[string]string{"url": d.StreamURL, "profile": profile})
			return
		}
	}
	_, streamURL, err := s.hub.previewStream(r.Context(), id, profile)
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": streamURL, "profile": profile})
}

// handleDevicePTZ 提供前端约定的 POST /api/v1/devices/{id}/ptz。
// 请求体中的 source 字段一律忽略：执行器授权只来自鉴权后的人工会话，绝不信任客户端自称的来源。
func (s *Server) handleDevicePTZ(w http.ResponseWriter, r *http.Request, id string) {
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	var body struct {
		Direction  model.PTZDirection `json:"direction"`
		Duration   int                `json:"duration"`
		DurationMS int                `json:"duration_ms"`
		Speed      float64            `json:"speed"`
		Source     string             `json:"source"`
	}
	if err := decodeJSON(r, &body); err != nil {
		handleError(w, err)
		return
	}
	_ = body.Source
	duration := body.Duration
	if duration <= 0 {
		duration = body.DurationMS
	}
	// 小米设备：复用本路由，把方向映射为 fork 的 motor operation 下发。
	// 执行器只在人工会话下动作（requireAdmin + Move 内部二次校验），其他协议行为不变。
	if s.hub.IsXiaomiDevice(id) {
		if s.xiaomiPTZ == nil {
			writeError(w, http.StatusServiceUnavailable, fmt.Errorf("小米云台代理未初始化"))
			return
		}
		if body.Direction == model.PTZStop {
			if err := s.xiaomiPTZ.Stop(r.Context(), id); err != nil {
				handleError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
			return
		}
		if err := s.xiaomiPTZ.Move(r.Context(), id, body.Direction, duration); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	cmd := model.PTZCommand{Direction: body.Direction, DurationMS: duration, Speed: body.Speed}
	if err := s.hub.PTZ().Move(r.Context(), id, cmd); err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handlePTZ(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/ptz/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		handleError(w, model.ErrNotFound)
		return
	}
	deviceID := parts[0]
	// 前端约定的全局停止：POST /api/v1/ptz/stop。
	// 小米云台没有 operation=0，停止即取消进行中的步进循环。
	if deviceID == "stop" {
		if err := s.hub.PTZ().StopAll(r.Context()); err != nil {
			handleError(w, err)
			return
		}
		if s.xiaomiPTZ != nil {
			s.xiaomiPTZ.ForceStopAll()
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
		return
	}
	if len(parts) == 2 && parts[1] == "stop" {
		if err := s.hub.PTZ().Stop(r.Context(), deviceID); err != nil {
			handleError(w, err)
			return
		}
		if s.xiaomiPTZ != nil {
			_ = s.xiaomiPTZ.Stop(r.Context(), deviceID)
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
		return
	}
	// 小米设备复用本路由：仅人工会话下动作，其余协议保持原 PTZController 行为。
	if s.hub.IsXiaomiDevice(deviceID) {
		if s.xiaomiPTZ == nil {
			writeError(w, http.StatusServiceUnavailable, fmt.Errorf("小米云台代理未初始化"))
			return
		}
		var body struct {
			Direction  model.PTZDirection `json:"direction"`
			Duration   int                `json:"duration"`
			DurationMS int                `json:"duration_ms"`
			Source     string             `json:"source"`
		}
		if err := decodeJSON(r, &body); err != nil {
			handleError(w, err)
			return
		}
		_ = body.Source // 忽略客户端自称来源，授权只来自人工会话
		duration := body.DurationMS
		if duration <= 0 {
			duration = body.Duration
		}
		if err := s.xiaomiPTZ.Move(r.Context(), deviceID, body.Direction, duration); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	var cmd model.PTZCommand
	if err := decodeJSON(r, &cmd); err != nil {
		handleError(w, err)
		return
	}
	if err := s.hub.PTZ().Move(r.Context(), deviceID, cmd); err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleAudio(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	deviceID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/audio/"), "/")
	var body struct {
		On bool `json:"on"`
	}
	if err := decodeJSON(r, &body); err != nil {
		handleError(w, err)
		return
	}
	if err := s.hub.Audio().Set(r.Context(), deviceID, body.On); err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleAudioAlias 提供前端约定的 POST /api/v1/audio（device_id 在请求体中）。
func (s *Server) handleAudioAlias(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	var body struct {
		DeviceID string `json:"device_id"`
		ID       string `json:"id"`
		On       bool   `json:"on"`
	}
	if err := decodeJSON(r, &body); err != nil {
		handleError(w, err)
		return
	}
	id := body.DeviceID
	if id == "" {
		id = body.ID
	}
	if id == "" {
		handleError(w, model.ErrNotFound)
		return
	}
	if err := s.hub.Audio().Set(r.Context(), id, body.On); err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleTalkAlias 提供前端约定的 POST /api/v1/talk（开始/结束由 action 或 on 指定）。
// 播送来源只调整持续会话的空闲看门狗，仍必须通过真人管理员会话。
func (s *Server) handleTalkAlias(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	var body struct {
		DeviceID string `json:"device_id"`
		ID       string `json:"id"`
		Mode     string `json:"mode"`
		Action   string `json:"action"`
		On       *bool  `json:"on"`
		Source   string `json:"source"`
	}
	if err := decodeJSON(r, &body); err != nil {
		handleError(w, err)
		return
	}
	_ = body.Source
	id := body.DeviceID
	if id == "" {
		id = body.ID
	}
	if id == "" {
		handleError(w, model.ErrNotFound)
		return
	}
	start := body.Action != "stop" && body.Action != "end" && body.Action != "off"
	if body.On != nil {
		start = *body.On
	}
	if start {
		ctx := r.Context()
		if body.Mode != "" {
			if body.Mode != model.TalkAuto && body.Mode != model.TalkBroadcast && body.Mode != model.TalkSeparate {
				handleError(w, model.ErrUnsupported)
				return
			}
			ctx = context.WithValue(ctx, model.TalkModeKey{}, body.Mode)
		}
		var startErr error
		if body.Source == "web_ui_broadcast" {
			startErr = s.hub.Talk().StartBroadcast(ctx, id)
		} else {
			startErr = s.hub.Talk().Start(ctx, id)
		}
		if err := startErr; err != nil {
			recordDiagnostic("talk", "error", err.Error())
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.hub.Talk().Status(id))
		return
	}
	// 仅结束指定设备的对讲会话，避免误停其他设备。
	if err := s.hub.Talk().Stop(r.Context(), id); err != nil {
		recordDiagnostic("talk", "error", err.Error())
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ended"})
}

func (s *Server) handleTalk(w http.ResponseWriter, r *http.Request) {
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	deviceID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/talk/"), "/")
	if id, ok := strings.CutSuffix(deviceID, "/audio"); ok {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, model.ErrUnsupported)
			return
		}
		audio, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1600))
		if err != nil || len(audio) == 0 || len(audio)%160 != 0 {
			writeError(w, http.StatusBadRequest, model.ErrUnsupported)
			return
		}
		if err := s.hub.Talk().WriteAudio(r.Context(), id, audio); err != nil {
			recordDiagnostic("talk", "error", "设备 "+id+" 音频写入失败: "+err.Error())
			handleError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch r.Method {
	case http.MethodPost:
		if err := s.hub.Talk().Start(r.Context(), deviceID); err != nil {
			recordDiagnostic("talk", "error", "设备 "+deviceID+" 建立对讲失败: "+err.Error())
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.hub.Talk().Status(deviceID))
	case http.MethodDelete:
		if err := s.hub.Talk().Stop(r.Context(), deviceID); err != nil {
			recordDiagnostic("talk", "error", "设备 "+deviceID+" 结束对讲失败: "+err.Error())
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ended"})
	default:
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST/DELETE"))
	}
}

// handleEventRules 管理事件规则。规则只能影响提醒/录像，永不驱动执行器。
func (s *Server) handleEventRules(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET/POST"))
		return
	}
	if r.Method == http.MethodPost {
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		if s.hub.Safety().Snapshot().SafetyStopped {
			handleError(w, model.ErrDisabled)
			return
		}
		var body struct {
			Enabled    *bool           `json:"enabled"`
			Automation *bool           `json:"automation"`
			Rules      map[string]bool `json:"rules"`
		}
		if err := decodeJSON(r, &body); err != nil {
			handleError(w, err)
			return
		}
		requested := body.Enabled
		if requested == nil {
			requested = body.Automation
		}
		if err := s.hub.updateEventRules(r.Context(), body.Rules, requested); err != nil {
			handleError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"rules":      s.hub.EventRules(),
		"automation": s.hub.Safety().AutomationEnabled(),
	})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.hub.Settings())
	case http.MethodPost:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		var body struct {
			Record struct {
				Days  int `json:"days"`
				MaxGB int `json:"max_gb"`
			} `json:"record"`
			RecordingPath string `json:"recording_path"`
		}
		if err := decodeJSON(r, &body); err != nil {
			handleError(w, err)
			return
		}
		if err := s.hub.UpdateRecordSettings(r.Context(), body.Record.Days, body.Record.MaxGB, body.RecordingPath); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.hub.Settings())
	default:
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET/POST"))
	}
}

// handleAuthSession 提供登录与会话查询：POST 校验用户名密码并签发会话 token，
// GET 返回当前会话角色。本接口没有 authRequired 包装，否则前端无法用它登录。
func (s *Server) handleAuthSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		if s.auth.FirstRun() {
			handleError(w, model.ErrFirstRun)
			return
		}
		userID, role, err := s.auth.Authenticate(r.Header.Get("Authorization"))
		if err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"authenticated": true,
			"role":          string(role),
			"user_id":       userID,
		})
	case http.MethodPost:
		var body struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := decodeJSON(r, &body); err != nil {
			handleError(w, err)
			return
		}
		token, userID, role, err := s.auth.Login(body.Username, body.Password)
		if err != nil {
			handleError(w, err)
			return
		}
		diagnostics.RecordAction(diagnostics.ActionLogin)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"authenticated": true,
			"role":          string(role),
			"token":         token,
			"user_id":       userID,
		})
	default:
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET/POST"))
	}
}

// handleAuthLogout 使当前会话 token 立即失效（登出/401 调用）。
func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	authorization := r.Header.Get("Authorization")
	if err := s.auth.Logout(authorization); err != nil {
		handleError(w, err)
		return
	}
	diagnostics.RecordAction(diagnostics.ActionLogout)
	owner := control.SessionID(bearerToken(authorization))
	s.hub.talk.CancelSession(owner)
	s.hub.ptz.CancelSession(owner)
	s.xiaomiPTZ.cancelSession(owner)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleEventList 返回最近事件列表快照（普通 JSON，可快速返回）。
// 与 /api/v1/events 的 SSE 长连接分工：页面初始化用本接口，实时增量用 SSE。
func (s *Server) handleEventList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
		return
	}
	if r.URL.Query().Has("history") {
		s.serveEventHistory(w, r)
		return
	}
	writeJSON(w, http.StatusOK, s.hub.RecentEvents())
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
		return
	}
	// 普通请求有写入期限。SSE 每次写事件或保活时单独限时，空闲时允许保持连接。
	controller := http.NewResponseController(w)
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("不支持事件推送"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	channel := s.hub.Subscribe(r.Context())
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if !s.auth.sessionActive(r.Header.Get("Authorization")) {
				return
			}
			_ = controller.SetWriteDeadline(time.Now().Add(20 * time.Second))
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case event, alive := <-channel:
			if !alive || !s.auth.sessionActive(r.Header.Get("Authorization")) {
				return
			}
			payload, err := json.Marshal(event)
			if err != nil {
				continue
			}
			_ = controller.SetWriteDeadline(time.Now().Add(20 * time.Second))
			if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleSafetyStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
		return
	}
	writeJSON(w, http.StatusOK, s.hub.Safety().Snapshot())
}

// handleSafetyStop 落实 SEC-WAF-01：一键安全停，禁止所有云台/对讲/录像。
// 这是唯一的"安全动作例外"：任何已鉴权家庭成员均可调用（停止不会产生物理动作），
// 但仍需通过 authRequired；恢复则必须管理员。
func (s *Server) handleSafetyStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	s.hub.SafetyStop()
	s.xiaomiPTZ.ForceStopAll()
	writeJSON(w, http.StatusOK, s.hub.Safety().Snapshot())
}

// handleSafetyRestore 恢复安全默认态：清除安全停锁存，但所有执行器与录像仍保持关闭，
// 必须由管理员逐个显式启用（SEC-WAF-01 / RES-04）。
func (s *Server) handleSafetyRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	if err := s.hub.Safety().ResetToDefaults(r.Context()); err != nil {
		handleError(w, err)
		return
	}
	s.afterSafetyChange()
	writeJSON(w, http.StatusOK, s.hub.Safety().Snapshot())
}

func (s *Server) handleSafety(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	var body struct {
		Key     string `json:"key"`
		Enabled bool   `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		handleError(w, err)
		return
	}
	var err error
	switch body.Key {
	case "ptz":
		err = s.hub.Safety().SetPTZ(r.Context(), body.Enabled)
	case "audio":
		err = s.hub.Safety().SetAudio(r.Context(), body.Enabled)
	case "record":
		err = s.hub.Safety().SetRecord(r.Context(), body.Enabled)
	case "automation":
		err = s.hub.Safety().SetAutomation(r.Context(), body.Enabled)
	case "reset":
		err = s.hub.Safety().ResetToDefaults(r.Context())
	default:
		err = fmt.Errorf("未知的安全开关: %s", body.Key)
	}
	if err != nil {
		handleError(w, err)
		return
	}
	s.afterSafetyChange()
	writeJSON(w, http.StatusOK, s.hub.Safety().Snapshot())
}

func (s *Server) afterSafetyChange() {
	state := s.hub.Safety().Snapshot()
	if !state.TalkEnabled {
		s.hub.talk.ForceStopAll()
	}
	if !state.PTZEnabled {
		s.xiaomiPTZ.ForceStopAll()
		s.hub.ptz.ForceStopAll()
	}
	s.hub.syncAlgorithms()
	if !state.RecordEnabled {
		s.hub.recorder.ForceStopAll()
	}
	s.hub.recorder.RefreshBuffers()
}

func (s *Server) handleAlgorithms(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.hub.AlgorithmSettings())
	case http.MethodPost:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		var body struct {
			Enabled    bool                `json:"enabled"`
			Model      string              `json:"model"`
			Devices    string              `json:"devices"`
			Targets    map[string][]string `json:"targets"`
			Revision   string              `json:"revision"`
			Confidence float64             `json:"confidence"`
			Action     string              `json:"action"`
		}
		if err := decodeJSON(r, &body); err != nil {
			handleError(w, err)
			return
		}
		if body.Action != "" && !model.ValidAlgorithmAction(body.Action) {
			writeError(w, http.StatusBadRequest, fmt.Errorf("事件动作仅允许 notify（仅提醒），拒绝执行器动作"))
			return
		}
		cfg := model.AlgorithmConfig{
			Enabled:    body.Enabled,
			Model:      body.Model,
			Devices:    body.Devices,
			Targets:    body.Targets,
			Confidence: body.Confidence,
			Action:     body.Action,
		}
		if err := s.hub.updateAlgorithmSettings(r.Context(), cfg, body.Revision); err != nil {
			if err == errAlgorithmConflict {
				writeError(w, http.StatusConflict, err)
				return
			}
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.hub.AlgorithmSettings())
	default:
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET/POST"))
	}
}

// handleStatic 提供 Web UI 静态资源；不越权访问 /api 路径。
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, model.ErrNotFound)
		return
	}
	if s.staticDir == "" {
		http.NotFound(w, r)
		return
	}
	cleanRoot := filepath.Clean(s.staticDir)
	relative := strings.TrimPrefix(filepath.Clean("/"+r.URL.Path), "/")
	target := filepath.Join(cleanRoot, relative)
	if target != cleanRoot && !strings.HasPrefix(target, cleanRoot+string(os.PathSeparator)) {
		http.NotFound(w, r)
		return
	}
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		target = filepath.Join(target, "index.html")
	}
	// 页面、样式和脚本一起升级。保留条件请求，避免跨版本复用旧样式或旧信令代码。
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, target)
}

func (s *Server) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeError(w, 405, errors.New("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	if !s.discovering.CompareAndSwap(false, true) {
		writeError(w, 409, errors.New("正在发现设备，请稍后重试"))
		return
	}
	defer s.discovering.Store(false)
	rows, err := protocol.DiscoverAt(r.Context(), r.URL.Query().Get("target"), 3*time.Second)
	if err != nil {
		writeError(w, 503, errors.New("组播发现不可用，请手动填写设备地址"))
		return
	}
	writeJSON(w, 200, map[string]any{"addresses": rows})
}
