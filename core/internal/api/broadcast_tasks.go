package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
)

// 即时与定时任务由管理员创建，服务端执行。客户端只能主动取消，无法回报结果。
const (
	broadcastTaskMaxCount    = 20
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
	mu     sync.Mutex
	dir    string
	refs   sync.Mutex // 串行化素材引用检查与删除
	wake   chan struct{}
	cancel map[string]context.CancelFunc
}

func newBroadcastTaskStore(dir string) *broadcastTaskStore {
	return &broadcastTaskStore{dir: dir, wake: make(chan struct{}, 1), cancel: make(map[string]context.CancelFunc)}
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
	for i := range index.Items {
		index.Items[i].Error = sanitizeBroadcastTaskError(index.Items[i].Error)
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
		if len(index.Items) > broadcastTaskMaxCount {
			return broadcastTask{}, fmt.Errorf("已有 %d 个未结束任务，请等待完成或先取消任务: %w", broadcastTaskMaxCount, model.ErrConflict)
		}
	}
	if err := t.persist(index); err != nil {
		return broadcastTask{}, err
	}
	return task, nil
}

func broadcastActive(status string) bool {
	return status == "scheduled" || status == "running" || status == "pending"
}

// 新索引始终按创建顺序追加。相同秒内创建的任务按写入顺序保留。
func pruneBroadcastTasks(items []broadcastTask, limit int) []broadcastTask {
	if len(items) <= limit {
		return items
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].CreatedAt < items[j].CreatedAt })
	excess := len(items) - limit
	kept := items[:0]
	for _, item := range items {
		if excess > 0 && !broadcastActive(item.Status) {
			excess--
			continue
		}
		kept = append(kept, item)
	}
	return kept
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
	for i, item := range index.Items {
		items[len(items)-1-i] = item
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].CreatedAt > items[j].CreatedAt })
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
				return broadcastTask{}, model.ErrConflict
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
		if err := t.persist(index); err != nil {
			return broadcastTask{}, err
		}
		if patch.Status == "canceled" && t.cancel[id] != nil {
			t.cancel[id]()
		}
		return updated, nil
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

// 仅允许执行器生成的中文原因、计数和本地工具名。兼容旧索引，禁止回显底层报错。
var broadcastReasonPattern = regexp.MustCompile(`^(?:[\p{Han}0-9 ，：；（）×]|ffmpeg|espeak-ng)*$`)

func sanitizeBroadcastTaskError(text string) string {
	text = strings.TrimSpace(text)
	if !broadcastReasonPattern.MatchString(text) {
		return "播送失败（详细原因已省略）"
	}
	if r := []rune(text); len(r) > 200 {
		return string(r[:200])
	}
	return text
}

// 索引和文件读写错误可能携带存储路径，只对外报告操作失败。
func writeBroadcastError(w http.ResponseWriter, err error) {
	status := statusForError(err)
	if status == http.StatusInternalServerError {
		err = errors.New("广播数据读写失败，请检查存储空间和权限")
	}
	writeError(w, status, err)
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
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		limit := broadcastTaskMaxCount
		items, err := s.broadcastTasks.list(limit)
		if err != nil {
			writeBroadcastError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"items": items})
	case http.MethodPost:
		if err := requireAdmin(r); err != nil {
			writeBroadcastError(w, err)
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
	if strings.ContainsRune(text, 0) {
		writeError(w, http.StatusBadRequest, errors.New("文字广播不能包含空字符"))
		return
	}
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
	if text == "" && len(mediaIDs) == 0 {
		writeError(w, http.StatusBadRequest, errors.New(broadcastExecErrNoAudio))
		return
	}
	scheduledAt := time.Now().UTC().Format(time.RFC3339)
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
		scheduledAt = when.UTC().Format(time.RFC3339)
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = "广播任务"
	}
	if len([]rune(name)) > broadcastTaskMaxNameLen {
		name = string([]rune(name)[:broadcastTaskMaxNameLen])
	}
	s.broadcastTasks.refs.Lock()
	defer s.broadcastTasks.refs.Unlock()
	for _, id := range mediaIDs {
		f, _, err := s.broadcastMedia.open(id)
		if err != nil {
			writeError(w, http.StatusBadRequest, errBroadcastMediaMissing)
			return
		}
		_ = f.Close()
	}
	task, err := s.broadcastTasks.create(broadcastTask{
		Name:        name,
		Status:      "scheduled",
		ScheduledAt: scheduledAt,
		DeviceIDs:   devices,
		MediaIDs:    mediaIDs,
		Text:        text,
		Voice:       voice,
	})
	if err != nil {
		writeBroadcastError(w, err)
		return
	}
	select {
	case s.broadcastTasks.wake <- struct{}{}:
	default:
	}
	diagnostics.RecordAction(diagnostics.ActionBroadcastSchedule)
	writeJSON(w, http.StatusCreated, map[string]interface{}{"item": task})
}

func (s *Server) handleBroadcastTaskItem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/broadcast/tasks/")
	id = strings.Trim(id, "/")
	if !validBroadcastMediaID(id) {
		handleError(w, model.ErrNotFound)
		return
	}
	switch r.Method {
	case http.MethodPatch:
		if err := requireAdmin(r); err != nil {
			writeBroadcastError(w, err)
			return
		}
		var body struct {
			Status string `json:"status"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if body.Status != "canceled" {
			writeError(w, http.StatusConflict, errors.New("客户端只允许取消广播"))
			return
		}
		updated, err := s.broadcastTasks.update(id, broadcastTask{Status: "canceled", OkDevices: -1, FailedDevices: -1})
		if err != nil {
			writeBroadcastError(w, err)
			return
		}
		diagnostics.RecordAction(diagnostics.ActionBroadcastCancel)
		writeJSON(w, http.StatusOK, map[string]interface{}{"item": updated})
	case http.MethodDelete:
		if err := requireAdmin(r); err != nil {
			writeBroadcastError(w, err)
			return
		}
		if err := s.broadcastTasks.remove(id); err != nil {
			writeBroadcastError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, errors.New("不支持的方法"))
	}
}
