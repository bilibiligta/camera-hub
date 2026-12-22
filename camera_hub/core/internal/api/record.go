package api

import (
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"strings"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/record"
)

// 保留原有策略字段，附加定时时段和真实的进程状态。轻量轮询走 /record/status。
type recordPolicyView struct {
	EventRecording bool            `json:"event_recording"`
	DeviceID       string          `json:"deviceId"`
	Enabled        bool            `json:"enabled"`
	Audio          bool            `json:"audio"`
	RetentionDays  int             `json:"retention_days"`
	MaxBytes       int64           `json:"max_bytes"`
	UsedBytes      int64           `json:"used_bytes"`
	Schedule       record.Schedule `json:"schedule"`
	record.Status
}

func (s *Server) policyView(plan model.RecordingPlan) recordPolicyView {
	recorder := s.hub.Recorder()
	cfg := recorder.Config()
	if plan.RetentionDays <= 0 {
		plan.RetentionDays = cfg.Days
	}
	if plan.MaxBytes <= 0 {
		plan.MaxBytes = int64(cfg.MaxGB) * 1024 * 1024 * 1024
	}
	return recordPolicyView{EventRecording: !plan.DisableEvents, DeviceID: plan.DeviceID, Enabled: plan.Enabled, Audio: plan.Audio,
		RetentionDays: plan.RetentionDays, MaxBytes: plan.MaxBytes, UsedBytes: recorder.DeviceUsage(plan.DeviceID).UsedBytes,
		Schedule: recorder.Schedule(plan.DeviceID), Status: recorder.Status(plan.DeviceID)}
}

func (s *Server) saveRecordPolicy(w http.ResponseWriter, r *http.Request, id string) {
	if s.hub.Safety().Snapshot().SafetyStopped {
		handleError(w, model.ErrDisabled)
		return
	}
	plan, exists := s.hub.Recorder().Plan(id)
	if !exists {
		handleError(w, model.ErrNotFound)
		return
	}
	var body struct {
		Enabled        *bool            `json:"enabled"`
		RetentionDays  int              `json:"retention_days"`
		MaxBytes       int64            `json:"max_bytes"`
		EventRecording *bool            `json:"event_recording"`
		Audio          *bool            `json:"audio"`
		Schedule       *record.Schedule `json:"schedule"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if body.RetentionDays < 0 || body.RetentionDays > 365 || body.MaxBytes < 0 {
		writeError(w, http.StatusBadRequest, errors.New("保留天数或容量无效"))
		return
	}
	if body.Enabled != nil {
		plan.Enabled = *body.Enabled
	}
	if body.RetentionDays > 0 {
		plan.RetentionDays = body.RetentionDays
	}
	if body.MaxBytes > 0 {
		plan.MaxBytes = body.MaxBytes
	}
	if body.EventRecording != nil {
		plan.DisableEvents = !*body.EventRecording
	}
	if body.Audio != nil {
		plan.Audio = *body.Audio
	}
	if err := s.hub.Recorder().SavePlan(plan, body.Schedule); err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.policyView(plan))
}

func (s *Server) handleRecord(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
	}
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/record/"), "/")
	parts := strings.Split(path, "/")
	recorder := s.hub.Recorder()
	if r.Method == http.MethodGet {
		switch path {
		case "storage":
			cfg := recorder.Config()
			writeJSON(w, http.StatusOK, record.StorageUsage(cfg.Dir, cfg.MaxGB))
			return
		case "policies":
			plans := recorder.Plans()
			views := make([]recordPolicyView, 0, len(plans))
			for _, p := range plans {
				views = append(views, s.policyView(p))
			}
			writeJSON(w, http.StatusOK, views)
			return
		case "status":
			statuses := make(map[string]record.Status)
			for _, p := range recorder.Plans() {
				statuses[p.DeviceID] = recorder.Status(p.DeviceID)
			}
			writeJSON(w, http.StatusOK, statuses)
			return
		}
	}
	if len(parts) == 2 && (parts[0] == "plans" || parts[0] == "policies") {
		switch r.Method {
		case http.MethodGet:
			plan, ok := recorder.Plan(parts[1])
			if !ok {
				handleError(w, model.ErrNotFound)
				return
			}
			writeJSON(w, http.StatusOK, s.policyView(plan))
		case http.MethodPut, http.MethodPost:
			s.saveRecordPolicy(w, r, parts[1])
		default:
			writeError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET、POST 或 PUT"))
		}
		return
	}
	if len(parts) != 1 || path == "" {
		handleError(w, model.ErrNotFound)
		return
	}
	if _, err := s.hub.Device(path); err != nil {
		handleError(w, err)
		return
	}
	switch r.Method {
	case http.MethodPost:
		var body struct {
			Audio      bool  `json:"audio"`
			DurationMS int64 `json:"duration_ms"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if body.DurationMS < 0 || body.DurationMS > math.MaxInt64/int64(time.Millisecond) {
			writeError(w, http.StatusBadRequest, errors.New("录像时长无效"))
			return
		}
		options := record.RecordOptions{Audio: body.Audio, Duration: time.Duration(body.DurationMS) * time.Millisecond}
		if err := recorder.Start(r.Context(), path, options); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "recording"})
	case http.MethodDelete:
		if err := recorder.Stop(r.Context(), path); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
	default:
		writeError(w, http.StatusMethodNotAllowed, errors.New("仅支持 POST 或 DELETE"))
	}
}

func (s *Server) handleRecordings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
		return
	}
	recorder := s.hub.Recorder()
	dir := recorder.Config().Dir
	files, err := record.ListRecordings(dir)
	if err != nil {
		handleError(w, err)
		return
	}
	ready := files[:0]
	for _, f := range files {
		if !recorder.IsWriting(dir, f.DeviceID, f.Name) {
			ready = append(ready, f)
		}
	}
	writeJSON(w, http.StatusOK, ready)
}

// handleRecordingDelete 兼容既有删除路由。认证通过后才可按字节范围读取，媒体不可缓存。
func (s *Server) handleRecordingDelete(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/recordings/"), "/")
	if len(parts) != 2 {
		handleError(w, model.ErrNotFound)
		return
	}
	id, name := parts[0], parts[1]
	recorder := s.hub.Recorder()
	switch r.Method {
	case http.MethodDelete:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		if err := recorder.DeleteRecording(id, name); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	case http.MethodGet, http.MethodHead:
		dir := recorder.Config().Dir
		f, err := record.OpenRecording(dir, id, name)
		if err != nil {
			handleError(w, err)
			return
		}
		defer f.Close()
		if recorder.IsWriting(dir, id, name) {
			handleError(w, fmt.Errorf("%w: 分片仍在录制", model.ErrConflict))
			return
		}
		info, err := f.Stat()
		if err != nil || info.Size() == 0 {
			handleError(w, model.ErrNotFound)
			return
		}
		mode := "inline"
		if r.URL.Query().Get("download") == "1" {
			mode = "attachment"
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Disposition", mime.FormatMediaType(mode, map[string]string{"filename": name}))
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// 回放大分片可能超过 JSON 接口写超时，给单次传输设置有限延长。
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(15 * time.Minute))
		http.ServeContent(w, r, name, info.ModTime(), f)
	default:
		writeError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET、HEAD 或 DELETE"))
	}
}
