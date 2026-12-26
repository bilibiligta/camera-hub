package api

// 嵌入令牌受限接口：/api/v1/embed/**。
//
// 安全边界（与平台现有 human-session 模型的关系）：
//  1. 管理接口（/embed/tokens）走管理员会话鉴权（authRequired + requireAdmin），
//     只有真人在 Web UI 登录后才能签发/撤销令牌；受限接口走令牌自身鉴权，二者互不混用。
//  2. 每个受限接口先校验 token + 来源 IP + feature + 设备范围，再进入业务逻辑；
//     功能被屏蔽或设备越权一律 403，绝不"降级放行"。
//  3. 物理动作（PTZ / 对讲）仍复用 control 层控制器与 SafetyState：
//     令牌只负责鉴权，不产生 bypass。为满足控制器"人工会话"入口约束，
//     在全部校验通过后合成带 "embed:" 审计前缀的会话上下文，
//     控制器内部的 SafetyState 检查、冷却、控制锁互斥、时长上限照常执行。
//  4. 来源 IP 只取 r.RemoteAddr，不信任任何代理头；令牌明文不写日志、不回显。

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/diagnostics"
	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"camera-hub/internal/record"
)

// remoteIPFromRequest 只从 TCP 对端取来源 IP。
// 刻意不读 X-Forwarded-For / X-Real-IP：这些头客户端可伪造，
// 一旦信任就等于把 IP 白名单变成摆设。
func remoteIPFromRequest(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// embedStatusForResult 把校验结果映射为 HTTP 状态码。
// 401：令牌/来源/有效期问题（与"令牌无效"同档，减少信息泄露）；
// 403：功能被屏蔽或设备不在授权范围（前端据此优雅隐藏卡片块）。
func embedStatusForResult(result embedCheckResult) int {
	switch result {
	case embedCheckOK:
		return http.StatusOK
	case embedCheckFeatureDenied, embedCheckDeviceDenied:
		return http.StatusForbidden
	case embedCheckIPDenied:
		return http.StatusUnauthorized
	default:
		return http.StatusUnauthorized
	}
}

func embedResultMessage(result embedCheckResult) string {
	switch result {
	case embedCheckFeatureDenied:
		return "该功能已被令牌屏蔽"
	case embedCheckDeviceDenied:
		return "设备不在令牌授权范围内"
	case embedCheckIPDenied:
		return "来源 IP 不在令牌白名单内"
	case embedCheckRevoked:
		return "令牌已撤销"
	case embedCheckExpired:
		return "令牌已过期"
	default:
		return "嵌入令牌无效"
	}
}

// authorizeEmbed 是受限接口的统一鉴权入口：
// Bearer 令牌 + 来源 IP + 所需功能（任一）+ 设备范围，任一不满足即写响应并返回 false。
// 成功时返回令牌 ID，供后续设备/事件结果按设备范围过滤。
func (s *Server) authorizeEmbed(w http.ResponseWriter, r *http.Request, requiredFeatures []string, deviceID string) (string, bool) {
	if s.embedTokens == nil {
		writeError(w, http.StatusServiceUnavailable, fmt.Errorf("嵌入令牌管理器未初始化"))
		return "", false
	}
	token := bearerToken(r.Header.Get("Authorization"))
	if token == "" {
		writeError(w, http.StatusUnauthorized, errors.New(embedResultMessage(embedCheckBadToken)))
		return "", false
	}
	result, tokenID := s.embedTokens.check(token, remoteIPFromRequest(r), requiredFeatures, deviceID)
	if result != embedCheckOK {
		writeError(w, embedStatusForResult(result), errors.New(embedResultMessage(result)))
		return "", false
	}
	return tokenID, true
}

// embedSessionContext 为已通过全部校验的嵌入请求合成控制器所需的会话上下文。
// 关键：只在校验通过后调用，且 UserID 带 "embed:" 前缀以便审计区分于真人在 Web UI 的操作。
// 控制器内部的 SafetyState / 冷却 / 控制锁 / 时长上限一概不绕过。
func embedSessionContext(r *http.Request, tokenID string) context.Context {
	return control.WithAuthenticatedSession(r.Context(), "embed:"+tokenID, model.RoleAdmin, "embed:"+tokenID)
}

// handleEmbedTokens 提供管理员令牌管理：
//   - POST /api/v1/embed/tokens 生成令牌（明文仅此一次返回）
//   - GET  /api/v1/embed/tokens 列出令牌（不含摘要/明文）
//
// 本接口由 authRequired 包装，且内部 requireAdmin，绝不认嵌入令牌。
func (s *Server) handleEmbedTokens(w http.ResponseWriter, r *http.Request) {
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	if s.embedTokens == nil {
		writeError(w, http.StatusServiceUnavailable, fmt.Errorf("嵌入令牌管理器未初始化"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		// 裸数组，小写 snake_case 字段，与前端约定一致。
		writeJSON(w, http.StatusOK, s.embedTokens.List())
	case http.MethodPost:
		var body struct {
			Name        string   `json:"name"`
			Features    []string `json:"features"`
			IPAllowlist []string `json:"ip_allowlist"`
			DeviceIDs   []string `json:"device_ids"`
			TTLSeconds  int64    `json:"ttl_seconds"`
		}
		if err := decodeJSON(r, &body); err != nil {
			handleError(w, err)
			return
		}
		var ttl time.Duration
		if body.TTLSeconds > 0 {
			ttl = time.Duration(body.TTLSeconds) * time.Second
		}
		id, plain, err := s.embedTokens.Create(body.Name, body.Features, body.IPAllowlist, body.DeviceIDs, ttl)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		// 明文令牌只在此响应出现一次；之后所有接口都不再回显。
		writeJSON(w, http.StatusCreated, map[string]interface{}{
			"id":           id,
			"token":        plain,
			"name":         strings.TrimSpace(body.Name),
			"features":     body.Features,
			"ip_allowlist": body.IPAllowlist,
			"device_ids":   body.DeviceIDs,
		})
	default:
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET/POST"))
	}
}

// handleEmbedTokenDelete 提供 DELETE /api/v1/embed/tokens/{id}，逻辑撤销令牌。
func (s *Server) handleEmbedTokenDelete(w http.ResponseWriter, r *http.Request) {
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 DELETE"))
		return
	}
	if s.embedTokens == nil {
		writeError(w, http.StatusServiceUnavailable, fmt.Errorf("嵌入令牌管理器未初始化"))
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/embed/tokens/"), "/")
	if id == "" {
		handleError(w, model.ErrNotFound)
		return
	}
	if err := s.embedTokens.Revoke(id); err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

// handleEmbedDevices 提供 GET /api/v1/embed/devices，返回令牌允许范围内的设备列表。
// 需要 live 功能：设备发现属于"查看实时画面"能力族；仍按设备范围过滤。
func (s *Server) handleEmbedDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
		return
	}
	tokenID, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureLive}, "")
	if !ok {
		return
	}
	scope := s.embedTokens.deviceScope(tokenID)
	out := make([]*model.Device, 0)
	for _, device := range s.hub.Devices() {
		if !deviceAllowed(scope, device.ID) {
			continue
		}
		out = append(out, device)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleEmbedDevice 分发 /api/v1/embed/devices/{id}/... 下的子接口。
// 每个子接口在调用前各自校验对应功能，避免"拿到流地址就能转动云台"的越权。
func (s *Server) handleEmbedDevice(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/embed/devices/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		handleError(w, model.ErrNotFound)
		return
	}
	id := parts[0]
	if len(parts) == 2 {
		switch parts[1] {
		case "snapshot":
			if r.Method != http.MethodGet {
				writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
				return
			}
			if _, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureLive}, id); ok {
				s.handleEmbedSnapshot(w, r, id)
			}
			return
		case "record_control", "analysis_control":
			s.embedControl(w, r, id, parts[1])
			return
		case "webrtc":
			if _, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureLive}, id); ok {
				s.handleWebRTCSignal(w, r, id)
			}
			return
		case "stream":
			if r.Method != http.MethodGet {
				writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
				return
			}
			if _, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureLive}, id); !ok {
				return
			}
			// 和主接口共享播放器入口，信令请求另行验证授权。
			s.handleStream(w, r, id)
			return
		case "ptz":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
				return
			}
			tokenID, ok := s.authorizeEmbed(w, r, []string{EmbedFeaturePTZ}, id)
			if !ok {
				return
			}
			s.handleEmbedPTZ(w, r, id, tokenID)
			return
		case "talk":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
				return
			}
			tokenID, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureTalk}, id)
			if !ok {
				return
			}
			s.handleEmbedTalk(w, r, id, tokenID)
			return
		case "recordings":
			if r.Method != http.MethodGet {
				writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
				return
			}
			tokenID, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureRecord}, id)
			if !ok {
				return
			}
			s.handleEmbedRecordings(w, r, id, tokenID)
			return
		}
	}
	// 录像回放：GET /api/v1/embed/devices/{id}/recordings/{name}/play。
	// name 是录像文件名（可含多个点，如 20260101_120000.mp4），故用 parts[3] 判断 /play 后缀。
	if len(parts) == 4 && parts[1] == "recordings" && parts[3] == "webrtc" && r.Method == http.MethodPost {
		token, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureRecord}, id)
		if !ok {
			return
		}
		s.handleEmbedRecordingPlay(w, r, id, parts[2], token)
		return
	}
	if len(parts) == 4 && parts[1] == "recordings" && parts[3] == "play" {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
			return
		}
		tokenID, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureRecord}, id)
		if !ok {
			return
		}
		s.handleEmbedRecordingPlay(w, r, id, parts[2], tokenID)
		return
	}
	handleError(w, model.ErrNotFound)
}

// handleEmbedPTZ 执行云台动作。
// 重要安全设计：令牌只通过 authorizeEmbed 做鉴权；真正的物理动作仍交给
// control.PTZController / XiaomiPTZProxy，二者的 SafetyState 检查、冷却、控制锁与时长上限
// 全部保留，不存在"持有 embed token 即可无限转动"的旁路。
func (s *Server) handleEmbedPTZ(w http.ResponseWriter, r *http.Request, id, tokenID string) {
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
	// 忽略客户端自称来源，授权只来自已校验的嵌入令牌。
	_ = body.Source
	// HA 集成使用 zoom_in / zoom_out 命名，平台模型使用 in / out；在此做兼容映射。
	switch body.Direction {
	case "zoom_in":
		body.Direction = model.PTZIn
	case "zoom_out":
		body.Direction = model.PTZOut
	}
	duration := body.DurationMS
	if duration <= 0 {
		duration = body.Duration
	}
	// 时长下限 50ms（避免瞬态误触发）、上限 2000ms（平台硬上限）；
	// 控制器内部还会按 SafetyConfig 再裁剪一次，双重保险。
	if duration < 50 {
		duration = 50
	}
	if duration > 2000 {
		duration = 2000
	}
	ctx := embedSessionContext(r, tokenID)

	// 停止属于安全动作：只取消进行中的步进/转动，不产生新的物理位移。
	if body.Direction == model.PTZStop {
		if s.hub.IsXiaomiDevice(id) {
			if s.xiaomiPTZ == nil {
				writeError(w, http.StatusServiceUnavailable, fmt.Errorf("小米云台代理未初始化"))
				return
			}
			if err := s.xiaomiPTZ.Stop(ctx, id); err != nil {
				handleError(w, err)
				return
			}
		} else if err := s.hub.PTZ().Move(ctx, id, model.PTZCommand{Direction: model.PTZStop}); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
		return
	}
	if !body.Direction.Valid() {
		writeError(w, http.StatusBadRequest, model.ErrUnsupported)
		return
	}

	if s.hub.IsXiaomiDevice(id) {
		if s.xiaomiPTZ == nil {
			writeError(w, http.StatusServiceUnavailable, fmt.Errorf("小米云台代理未初始化"))
			return
		}
		if err := s.xiaomiPTZ.Move(ctx, id, body.Direction, duration); err != nil {
			handleError(w, err)
			return
		}
	} else {
		cmd := model.PTZCommand{Direction: body.Direction, DurationMS: duration, Speed: body.Speed}
		if err := s.hub.PTZ().Move(ctx, id, cmd); err != nil {
			handleError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleEmbedTalk 发起/结束对讲。
// 手动对讲由 SafetyState.TalkEnabled() 统一把关；令牌无法绕过一键安全停。
// 会话有硬超时（TalkMaxDuration）自动结束并释放音频链路，避免残留拾音。
func (s *Server) handleEmbedTalk(w http.ResponseWriter, r *http.Request, id, tokenID string) {
	var body struct {
		Audio    string `json:"audio"`
		Session  string `json:"session"`
		DeviceID string `json:"device_id"`
		ID       string `json:"id"`
		Action   string `json:"action"`
		On       *bool  `json:"on"`
		Source   string `json:"source"`
	}
	if err := decodeJSON(r, &body); err != nil {
		handleError(w, err)
		return
	}
	_ = body.Source
	_ = body.DeviceID
	_ = body.ID
	// 路径 id 为权威，不信任请求体中的设备标识。
	if body.Session != "" {
		if len(body.Session) != 32 {
			writeError(w, 400, model.ErrUnsupported)
			return
		}
		if _, err := hex.DecodeString(body.Session); err != nil {
			writeError(w, 400, model.ErrUnsupported)
			return
		}
		tokenID += ":" + body.Session
	}
	ctx := embedSessionContext(r, tokenID)
	if body.Action == "audio" || body.Audio != "" {
		if body.Action != "audio" || len(body.Audio) > 2136 || body.On != nil || body.Session == "" {
			writeError(w, 400, model.ErrUnsupported)
			return
		}
		audio, err := base64.StdEncoding.DecodeString(body.Audio)
		if err != nil || len(audio) == 0 || len(audio) > 1600 || len(audio)%160 != 0 {
			writeError(w, 400, model.ErrUnsupported)
			return
		}
		if err := s.hub.Talk().WriteAudio(ctx, id, audio); err != nil {
			handleError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if body.On == nil && body.Action != "start" && body.Action != "stop" && body.Action != "end" && body.Action != "off" {
		writeError(w, 400, model.ErrUnsupported)
		return
	}
	start := body.Action != "stop" && body.Action != "end" && body.Action != "off"
	if body.On != nil {
		start = *body.On
	}
	if start {
		if err := s.hub.Talk().Start(ctx, id); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.hub.Talk().Status(id))
		return
	}
	if err := s.hub.Talk().Stop(ctx, id); err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ended"})
}

// embedRecordingView 在录像元数据上附加相对回放地址。
// play_url 是相对路径，HA 集成须用其配置的 base_url 拼接后再请求，并带 Bearer 嵌入令牌；
// 不在其中嵌入令牌，避免令牌进入浏览器历史/日志。
type embedRecordingView struct {
	record.RecordingInfo
	PlayURL string `json:"play_url"`
}

// handleEmbedRecordings 返回指定设备的录像文件列表（只读取，不受安全停影响）。
// 先按令牌设备范围鉴权，再按录像记录的 DeviceID 二次过滤，防止路径猜测越权。
func (s *Server) handleEmbedRecordings(w http.ResponseWriter, r *http.Request, id, tokenID string) {
	scope := s.embedTokens.deviceScope(tokenID)
	if !deviceAllowed(scope, id) {
		writeError(w, http.StatusForbidden, errors.New(embedResultMessage(embedCheckDeviceDenied)))
		return
	}
	items, err := record.ListRecordings(filepath.Clean(s.hub.RecordDir()))
	if err != nil {
		handleError(w, err)
		return
	}
	out := make([]embedRecordingView, 0, len(items))
	for _, item := range items {
		if item.DeviceID != id {
			continue
		}
		out = append(out, embedRecordingView{
			RecordingInfo: item,
			PlayURL: "/api/v1/embed/devices/" + url.PathEscape(id) +
				"/recordings/" + url.PathEscape(item.Name) + "/play",
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// resolveEmbedRecordingPath 在录像根目录内解析录像文件，落实路径穿越防护：
//  1. deviceID 与 name 必须是纯 basename，禁止任何路径分隔符与 ".."；
//  2. 拼装后再次用 filepath.Clean + 前缀判断确认目标仍位于 <root>/<deviceID> 内；
//  3. 必须是已存在的普通文件。
//
// 与 handleRecordingDelete 的防护同规格，但只读不删。
func resolveEmbedRecordingPath(root, deviceID, name string) (string, error) {
	if strings.TrimSpace(deviceID) == "" || strings.TrimSpace(name) == "" {
		return "", model.ErrNotFound
	}
	if deviceID != filepath.Base(deviceID) || strings.ContainsAny(deviceID, `/\\`) || strings.Contains(deviceID, "..") {
		return "", errors.New("非法的设备标识")
	}
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\\`) || strings.Contains(name, "..") {
		return "", errors.New("非法的录像文件名")
	}
	cleanRoot := filepath.Clean(root)
	deviceDir := filepath.Join(cleanRoot, deviceID)
	target := filepath.Clean(filepath.Join(deviceDir, name))
	if target != deviceDir && !strings.HasPrefix(target, deviceDir+string(os.PathSeparator)) {
		return "", errors.New("非法的录像路径")
	}
	if !strings.HasPrefix(target, cleanRoot+string(os.PathSeparator)) {
		return "", errors.New("非法的录像路径")
	}
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		return "", model.ErrNotFound
	}
	return target, nil
}

// embedRecordingStreamName 是客户端可见的稳定录像标识。
func embedRecordingStreamName(deviceID, name string) string {
	sum := sha256.Sum256([]byte(deviceID + "\x00" + name))
	return "rec-" + hex.EncodeToString(sum[:])[:20]
}

// handleEmbedRecordingPlay 在 record 授权范围内打开已完成的普通录像。
// GET 只返回相对信令入口。POST 用已打开的本机文件建立单独回放，不向媒体服务注册文件。
func (s *Server) handleEmbedRecordingPlay(w http.ResponseWriter, r *http.Request, deviceID, name, tokenID string) {
	scope := s.embedTokens.deviceScope(tokenID)
	if !deviceAllowed(scope, deviceID) {
		writeError(w, http.StatusForbidden, errors.New(embedResultMessage(embedCheckDeviceDenied)))
		return
	}
	dir := s.hub.RecordDir()
	if s.hub.Recorder().IsWriting(dir, deviceID, name) {
		handleError(w, model.ErrConflict)
		return
	}
	file, err := record.OpenRecording(dir, deviceID, name)
	if err != nil {
		handleError(w, err)
		return
	}
	if r.Method == http.MethodPost {
		offer := readPreviewOffer(w, r)
		if offer == nil {
			_ = file.Close()
			return
		}
		s.hub.detectorMu.Lock()
		life := s.hub.runCtx
		s.hub.detectorMu.Unlock()
		if life == nil || life.Err() != nil {
			_ = file.Close()
			handleError(w, model.ErrDisabled)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		response, err := media.Replay(ctx, life, file, offer, s.hub.transcodeLimiter)
		if errors.Is(err, media.ErrBudget) {
			writeError(w, http.StatusServiceUnavailable, err)
			return
		}
		if err != nil || len(response) == 0 || len(response) > maxSDP {
			writeError(w, http.StatusBadGateway, errors.New("录像回放协商失败，请检查录像编码与文件完整性"))
			return
		}
		diagnostics.RecordAction(diagnostics.ActionPlayback)
		writePreviewAnswer(w, response)
		return
	}
	_ = file.Close()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"url":     "/api/v1/embed/devices/" + url.PathEscape(deviceID) + "/recordings/" + url.PathEscape(name) + "/webrtc",
		"profile": "record", "stream_name": embedRecordingStreamName(deviceID, name), "container": "mp4", "device_id": deviceID, "name": name,
	})
}

// handleEmbedEvents 返回最近告警/算法事件快照。
// 需要 alarm 或 algo 任一功能；按令牌设备范围过滤，不暴露范围外设备的事件。
func (s *Server) handleEmbedEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
		return
	}
	tokenID, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureAlarm, EmbedFeatureAlgo}, "")
	if !ok {
		return
	}
	scope := s.embedTokens.deviceScope(tokenID)
	out := make([]model.Event, 0)
	for _, event := range s.hub.RecentEvents() {
		if !deviceAllowed(scope, event.DeviceID) {
			continue
		}
		out = append(out, event)
	}
	writeJSON(w, http.StatusOK, out)
}
