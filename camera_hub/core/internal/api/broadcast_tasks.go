package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/model"
)

// 广播任务记录：只记录"谁在什么时候对哪些设备播了什么、结果如何"。
//
// 执行边界（2026-12-23 用户裁决 ⑦ 后调整，v1.7.32 起）：
//   - 立即播送：由持真人会话的前端在播送过程中回报状态，本文件只做校验与存储。
//   - 定时播送：到点执行由进程内执行器 broadcast_exec.go 负责。该执行器只认领
//     status==scheduled 的任务，走 control 包的特权链路（StartScheduled/WriteScheduled），
//     不经过任何 HTTP 鉴权入口，也不为事件或算法触发开辟通道。
//   - 执行器受安全态、全局控制锁、单任务时长上限与诊断审计约束；远程/算法路径
//     拿不到该特权句柄，因此"事件触发广播"仍不可达。
const (
	broadcastTaskMaxCount    = 200
	broadcastTaskMaxNameLen  = 120
	broadcastTaskMaxTextLen  = 200
	broadcastTaskMaxDevices  = 50
	broadcastTaskMaxMediaIDs = 50
)

// 任务状态机。终态不可再变。
var broadcastTaskTransitions = map[string][]string{
	"pending":   {"running", "canceled", "failed"},
	"scheduled": {"running", "canceled", "failed"},
	"running":   {"done", "failed", "canceled"},
	"done":      {},
	"failed":    {},
	"canceled":  {},
}

type broadcastTask struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Status        string   `json:"status"`
	CreatedAt     string   `json:"created_at"`
	ScheduledAt   string   `json:"scheduled_at,omitempty"`
	StartedAt     string   `json:"started_at,omitempty"`
	EndedAt       string   `json:"ended_at,omitempty"`
	DeviceIDs     []string `json:"device_ids"`
	MediaIDs      []string `json:"media_ids,omitempty"`
	Text          string   `json:"text,omitempty"`
	Voice         string   `json:"voice,omitempty"`
	TotalDevices  int      `json:"total_devices"`
	OkDevices     int      `json:"ok_devices"`
	FailedDevices int      `json:"failed_devices"`
	Error         string   `json:"error,omitempty"`
}

type broadcastTaskIndex struct {
	Items []broadcastTask `json:"items"`
}

type broadcastTaskStore struct {
	mu  sync.Mutex
	dir string
}

func newBroadcastTaskStore(dir string) *broadcastTaskStore {
	return &broadcastTaskStore{dir: dir}
}

func (t *broadcastTaskStore) indexPath() string { return filepath.Join(t.dir, "tasks.json") }

func (t *broadcastTaskStore) load() (broadcastTaskIndex, error) {
	data, err := os.ReadFile(t.indexPath())
	if err != nil {
		if os.IsNotExist(err) {
			return broadcastTaskIndex{}, nil
		}
		return broadcastTaskIndex{}, fmt.Errorf("读取广播任务失败: %w", err)
	}
	var index broadcastTaskIndex
	if err := json.Unmarshal(data, &index); err != nil {
		return broadcastTaskIndex{}, fmt.Errorf("解析广播任务失败: %w", err)
	}
	return index, nil
}

func (t *broadcastTaskStore) persist(index broadcastTaskIndex) error {
	if err := os.MkdirAll(t.dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	tmp := t.indexPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, t.indexPath()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Chmod(t.indexPath(), 0600)
}

// create 追加一条任务。超过上限时按创建时间淘汰最旧的非运行中任务。
func (t *broadcastTaskStore) create(task broadcastTask) (broadcastTask, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	index, err := t.load()
	if err != nil {
		return broadcastTask{}, err
	}
	id, err := newBroadcastMediaID()
	if err != nil {
		return broadcastTask{}, err
	}
	task.ID = id
	task.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	if task.TotalDevices == 0 {
		task.TotalDevices = len(task.DeviceIDs)
	}
	index.Items = append(index.Items, task)
	if len(index.Items) > broadcastTaskMaxCount {
		index.Items = pruneBroadcastTasks(index.Items, broadcastTaskMaxCount)
	}
	if err := t.persist(index); err != nil {
		return broadcastTask{}, err
	}
	return task, nil
}

// pruneBroadcastTasks 保留最近的任务，绝不淘汰仍在运行的任务。
func pruneBroadcastTasks(items []broadcastTask, limit int) []broadcastTask {
	if len(items) <= limit {
		return items
	}
	sorted := make([]broadcastTask, len(items))
	copy(sorted, items)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].CreatedAt > sorted[j].CreatedAt })
	kept := make([]broadcastTask, 0, limit)
	running := make([]broadcastTask, 0, 4)
	for _, item := range sorted {
		if item.Status == "running" {
			running = append(running, item)
			continue
		}
		if len(kept)+len(running) < limit {
			kept = append(kept, item)
		}
	}
	return append(kept, running...)
}

// list 返回最近的任务，newest first。
func (t *broadcastTaskStore) list(limit int) ([]broadcastTask, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	index, err := t.load()
	if err != nil {
		return nil, err
	}
	items := make([]broadcastTask, len(index.Items))
	copy(items, index.Items)
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt > items[j].CreatedAt })
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

// update 应用状态与结果更新，并校验状态机。
func (t *broadcastTaskStore) update(id string, patch broadcastTask) (broadcastTask, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	index, err := t.load()
	if err != nil {
		return broadcastTask{}, err
	}
	for i := range index.Items {
		item := &index.Items[i]
		if item.ID != id {
			continue
		}
		if patch.Status != "" {
			if patch.Status == item.Status {
				// 同状态的重复回报（例如周期性进度上报）只更新结果字段。
			} else if !allowedBroadcastTransition(item.Status, patch.Status) {
				return broadcastTask{}, fmt.Errorf("任务状态不能从 %s 变为 %s: %w", item.Status, patch.Status, model.ErrConflict)
			} else {
				item.Status = patch.Status
				switch patch.Status {
				case "running":
					if item.StartedAt == "" {
						item.StartedAt = time.Now().UTC().Format(time.RFC3339)
					}
				case "done", "failed", "canceled":
					item.EndedAt = time.Now().UTC().Format(time.RFC3339)
				}
			}
		}
		if patch.OkDevices >= 0 {
			item.OkDevices = patch.OkDevices
		}
		if patch.FailedDevices >= 0 {
			item.FailedDevices = patch.FailedDevices
		}
		if patch.Error != "" {
			item.Error = sanitizeBroadcastTaskError(patch.Error)
		}
		updated := *item
		return updated, t.persist(index)
	}
	return broadcastTask{}, model.ErrNotFound
}

func allowedBroadcastTransition(from, to string) bool {
	for _, candidate := range broadcastTaskTransitions[from] {
		if candidate == to {
			return true
		}
	}
	return false
}

// sanitizeBroadcastTaskError 去掉可能夹带凭据的错误文本，只保留长度受限的单行摘要。
func sanitizeBroadcastTaskError(text string) string {
	text = strings.ReplaceAll(text, "\n", " ")
	text = strings.ReplaceAll(text, "\r", " ")
	text = strings.TrimSpace(text)
	if len([]rune(text)) > 200 {
		text = string([]rune(text)[:200])
	}
	lower := strings.ToLower(text)
	for _, marker := range []string{"password", "token", "secret", "rtsp://", "http://", "https://", "@"} {
		if strings.Contains(lower, marker) {
			return "播送失败（详细原因已省略）"
		}
	}
	return text
}

func (t *broadcastTaskStore) remove(id string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	index, err := t.load()
	if err != nil {
		return err
	}
	for i, item := range index.Items {
		if item.ID != id {
			continue
		}
		if item.Status == "running" {
			return model.ErrConflict
		}
		index.Items = append(index.Items[:i], index.Items[i+1:]...)
		return t.persist(index)
	}
	return model.ErrNotFound
}

// --- HTTP 处理器 ---

func (s *Server) handleBroadcastTasks(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		limit := 50
		items, err := s.broadcastTasks.list(limit)
		if err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"items": items})
	case http.MethodPost:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		s.createBroadcastTask(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, errors.New("不支持的方法"))
	}
}

func (s *Server) createBroadcastTask(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        string   `json:"name"`
		ScheduledAt string   `json:"scheduled_at"`
		DeviceIDs   []string `json:"device_ids"`
		MediaIDs    []string `json:"media_ids"`
		Text        string   `json:"text"`
		Voice       string   `json:"voice"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if len(body.DeviceIDs) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("至少选择一台设备"))
		return
	}
	if len(body.DeviceIDs) > broadcastTaskMaxDevices || len(body.MediaIDs) > broadcastTaskMaxMediaIDs {
		writeError(w, http.StatusBadRequest, errors.New("设备或音频数量超出上限"))
		return
	}
	devices := make([]string, 0, len(body.DeviceIDs))
	seen := make(map[string]bool, len(body.DeviceIDs))
	for _, id := range body.DeviceIDs {
		id = strings.TrimSpace(id)
		if !validDeviceID.MatchString(id) || seen[id] {
			writeError(w, http.StatusBadRequest, errors.New("设备标识无效或重复"))
			return
		}
		seen[id] = true
		devices = append(devices, id)
	}
	mediaIDs := make([]string, 0, len(body.MediaIDs))
	for _, id := range body.MediaIDs {
		id = strings.TrimSpace(id)
		if !validBroadcastMediaID(id) {
			writeError(w, http.StatusBadRequest, errors.New("音频标识无效"))
			return
		}
		mediaIDs = append(mediaIDs, id)
	}
	text := strings.TrimSpace(body.Text)
	if len([]rune(text)) > broadcastTaskMaxTextLen {
		writeError(w, http.StatusBadRequest, fmt.Errorf("文字广播不能超过 %d 字", broadcastTaskMaxTextLen))
		return
	}
	voice := ""
	if text != "" {
		voice = strings.TrimSpace(body.Voice)
		if voice == "" {
			// 未指定时默认中文；显式指定则必须落在白名单内。
			voice = "cmn"
		}
		if voice != "cmn" && voice != "en-us" {
			writeError(w, http.StatusBadRequest, errors.New("语音只能是 cmn 或 en-us"))
			return
		}
	}
	status := "pending"
	scheduledAt := ""
	if raw := strings.TrimSpace(body.ScheduledAt); raw != "" {
		when, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New("定时时间格式必须为 RFC3339"))
			return
		}
		if when.Before(time.Now().Add(-time.Minute)) {
			writeError(w, http.StatusBadRequest, errors.New("定时时间已过期"))
			return
		}
		status = "scheduled"
		scheduledAt = when.UTC().Format(time.RFC3339)
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = "广播任务"
	}
	if len([]rune(name)) > broadcastTaskMaxNameLen {
		name = string([]rune(name)[:broadcastTaskMaxNameLen])
	}
	task, err := s.broadcastTasks.create(broadcastTask{
		Name:        name,
		Status:      status,
		ScheduledAt: scheduledAt,
		DeviceIDs:   devices,
		MediaIDs:    mediaIDs,
		Text:        text,
		Voice:       voice,
	})
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]interface{}{"item": task})
}

func (s *Server) handleBroadcastTaskItem(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/broadcast/tasks/")
	id = strings.Trim(id, "/")
	if !validBroadcastMediaID(id) {
		handleError(w, model.ErrNotFound)
		return
	}
	switch r.Method {
	case http.MethodPatch:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		var body struct {
			Status        string `json:"status"`
			OkDevices     int    `json:"ok_devices"`
			FailedDevices int    `json:"failed_devices"`
			Error         string `json:"error"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if body.Status != "" {
			if _, known := broadcastTaskTransitions[body.Status]; !known {
				writeError(w, http.StatusBadRequest, errors.New("未知的任务状态"))
				return
			}
		}
		updated, err := s.broadcastTasks.update(id, broadcastTask{
			Status:        body.Status,
			OkDevices:     body.OkDevices,
			FailedDevices: body.FailedDevices,
			Error:         body.Error,
		})
		if err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"item": updated})
	case http.MethodDelete:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		if err := s.broadcastTasks.remove(id); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, errors.New("不支持的方法"))
	}
}
