package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/model"
)

// 广播媒体库：服务端保存广播用音频文件，供多个浏览器/会话复用。
//
// 设计约束（与项目安全规则一致）：
//   - 只存文件与元数据，不存任何凭据；文件名由服务端生成，用户提供的名字只作展示。
//   - 上传和删除都要真人管理员会话；下载走同一鉴权。
//   - 容量有硬上限，避免把 HAOS/NAS 磁盘写满。
//   - 音频在播放时仍然由浏览器解码成 G.711 A-law 后走既有 /api/v1/talk/{id}/audio
//     通道，因此这里不会成为新的执行器入口。
const (
	broadcastMediaMaxFileBytes = 10 << 20  // 单文件 10 MiB
	broadcastMediaMaxTotal     = 200 << 20 // 库总量 200 MiB
	broadcastMediaMaxCount     = 20        // 条目数上限
	broadcastMediaMaxNameLen   = 120
)

// broadcastMediaExts 是允许的扩展名。播放依赖浏览器 decodeAudioData，
// 这里只做第一道过滤，真正的解码失败由前端提示。
var broadcastMediaExts = map[string]bool{
	".wav": true, ".mp3": true, ".m4a": true, ".aac": true, ".ogg": true, ".flac": true, ".webm": true,
}

// broadcastMediaItem 是媒体库条目。URL 由服务端拼，前端不需要自己猜路径。
type broadcastMediaItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Ext       string `json:"ext"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"created_at"`
	URL       string `json:"url"`
}

type broadcastMediaIndex struct {
	Items []broadcastMediaItem `json:"items"`
}

// broadcastMediaStore 管理 <录像目录父目录>/broadcast-media 下的音频文件。
type broadcastMediaStore struct {
	mu  sync.Mutex
	dir string
}

func newBroadcastMediaStore(dir string) *broadcastMediaStore {
	return &broadcastMediaStore{dir: dir}
}

// broadcastDataDir 推导广播数据目录：取录像目录 cfg.Record.Dir 的父目录，在其下建 broadcast-media；
// 与录像文件分开放，避免清理录像时误删广播音频。
// cfg.Record.Dir 为空（或仍是未展开的占位路径）时，回退到 settings.json 同级的 broadcast-media。
func broadcastDataDir(cfg *model.Config) string {
	if cfg != nil {
		if recordDir := strings.TrimSpace(cfg.Record.Dir); recordDir != "" &&
			!strings.HasPrefix(recordDir, "<") {
			return filepath.Join(filepath.Dir(filepath.Clean(recordDir)), "broadcast-media")
		}
		if settingsFile := strings.TrimSpace(cfg.SettingsFile); settingsFile != "" &&
			!strings.HasPrefix(settingsFile, "<") {
			return filepath.Join(filepath.Dir(settingsFile), "broadcast-media")
		}
	}
	return "broadcast-media"
}

func (m *broadcastMediaStore) indexPath() string { return filepath.Join(m.dir, "index.json") }

// load 读取索引；文件不存在时返回空索引。
func (m *broadcastMediaStore) load() (broadcastMediaIndex, error) {
	data, err := os.ReadFile(m.indexPath())
	if err != nil {
		if os.IsNotExist(err) {
			return broadcastMediaIndex{}, nil
		}
		return broadcastMediaIndex{}, fmt.Errorf("读取媒体库索引失败: %w", err)
	}
	var index broadcastMediaIndex
	if err := json.Unmarshal(data, &index); err != nil {
		return broadcastMediaIndex{}, fmt.Errorf("解析媒体库索引失败: %w", err)
	}
	return index, nil
}

// persist 原子写索引（0600，父目录 0700）。
func (m *broadcastMediaStore) persist(index broadcastMediaIndex) error {
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.indexPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.indexPath()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Chmod(m.indexPath(), 0600)
}

// totalBytes 汇总已用容量。
func totalBytes(items []broadcastMediaItem) int64 {
	var total int64
	for _, item := range items {
		total += item.Size
	}
	return total
}

// mediaPath 由服务端 ID 组装文件路径；ID 格式非法时返回空串。
func (m *broadcastMediaStore) mediaPath(id, ext string) string {
	if !validBroadcastMediaID(id) || !broadcastMediaExts[ext] {
		return ""
	}
	return filepath.Join(m.dir, id+ext)
}

func validBroadcastMediaID(id string) bool {
	if len(id) < 16 || len(id) > 32 {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func newBroadcastMediaID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// sanitizeMediaName 把用户提供的文件名压成可展示的安全串（不含路径分隔符与控制字符）。
func sanitizeMediaName(name, ext string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(name)
	cleaned := make([]rune, 0, len(name))
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			continue
		}
		cleaned = append(cleaned, r)
	}
	name = string(cleaned)
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "广播音频" + ext
	}
	if len([]rune(name)) > broadcastMediaMaxNameLen {
		name = string([]rune(name)[:broadcastMediaMaxNameLen])
	}
	return name
}

// save 校验并落盘一个上传文件。调用方已完成鉴权与请求体上限保护。
func (m *broadcastMediaStore) save(filename string, data []byte) (broadcastMediaItem, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	if !broadcastMediaExts[ext] {
		return broadcastMediaItem{}, errors.New("不支持的音频格式")
	}
	if len(data) == 0 {
		return broadcastMediaItem{}, errors.New("音频内容为空")
	}
	if int64(len(data)) > broadcastMediaMaxFileBytes {
		return broadcastMediaItem{}, fmt.Errorf("单个音频不能超过 %d MB", broadcastMediaMaxFileBytes>>20)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	index, err := m.load()
	if err != nil {
		return broadcastMediaItem{}, err
	}
	if totalBytes(index.Items)+int64(len(data)) > broadcastMediaMaxTotal {
		return broadcastMediaItem{}, fmt.Errorf("媒体库总容量不能超过 %d MB，请先删除旧音频", broadcastMediaMaxTotal>>20)
	}
	if len(index.Items) >= broadcastMediaMaxCount {
		return broadcastMediaItem{}, fmt.Errorf("媒体库最多 %d 个音频，请先删除旧音频", broadcastMediaMaxCount)
	}

	id, err := newBroadcastMediaID()
	if err != nil {
		return broadcastMediaItem{}, err
	}
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return broadcastMediaItem{}, err
	}
	path := m.mediaPath(id, ext)
	if path == "" {
		return broadcastMediaItem{}, errors.New("音频标识无效")
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		return broadcastMediaItem{}, err
	}
	item := broadcastMediaItem{
		ID:        id,
		Name:      sanitizeMediaName(filename, ext),
		Ext:       ext,
		Size:      int64(len(data)),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		URL:       "/api/v1/broadcast/media/" + id,
	}
	index.Items = append(index.Items, item)
	if err := m.persist(index); err != nil {
		_ = os.Remove(path)
		return broadcastMediaItem{}, err
	}
	return item, nil
}

// list 按创建时间倒序返回条目。
func (m *broadcastMediaStore) list() ([]broadcastMediaItem, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	index, err := m.load()
	if err != nil {
		return nil, 0, err
	}
	items := make([]broadcastMediaItem, len(index.Items))
	copy(items, index.Items)
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt > items[j].CreatedAt })
	return items, totalBytes(items), nil
}

// open 返回可供下载的文件与元数据。
func (m *broadcastMediaStore) open(id string) (*os.File, broadcastMediaItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	index, err := m.load()
	if err != nil {
		return nil, broadcastMediaItem{}, err
	}
	for _, item := range index.Items {
		if item.ID != id {
			continue
		}
		path := m.mediaPath(item.ID, item.Ext)
		if path == "" {
			return nil, broadcastMediaItem{}, errors.New("音频标识无效")
		}
		file, err := os.Open(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, broadcastMediaItem{}, model.ErrNotFound
			}
			return nil, broadcastMediaItem{}, err
		}
		return file, item, nil
	}
	return nil, broadcastMediaItem{}, model.ErrNotFound
}

// remove 删除文件与索引条目。
func (m *broadcastMediaStore) rename(id, name string) (broadcastMediaItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	index, err := m.load()
	if err != nil {
		return broadcastMediaItem{}, err
	}
	for i, item := range index.Items {
		if item.ID == id {
			item.Name = sanitizeMediaName(name, item.Ext)
			index.Items[i] = item
			return item, m.persist(index)
		}
	}
	return broadcastMediaItem{}, model.ErrNotFound
}

func (m *broadcastMediaStore) remove(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	index, err := m.load()
	if err != nil {
		return err
	}
	for i, item := range index.Items {
		if item.ID != id {
			continue
		}
		path := m.mediaPath(item.ID, item.Ext)
		if path == "" {
			return errors.New("音频标识无效")
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		index.Items = append(index.Items[:i], index.Items[i+1:]...)
		return m.persist(index)
	}
	return model.ErrNotFound
}

// --- HTTP 处理器 ---

func (s *Server) handleBroadcastMedia(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, total, err := s.broadcastMedia.list()
		if err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"items":          items,
			"total_bytes":    total,
			"limit_bytes":    int64(broadcastMediaMaxTotal),
			"max_file_bytes": int64(broadcastMediaMaxFileBytes),
		})
	case http.MethodPost:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		s.uploadBroadcastMedia(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, errors.New("不支持的方法"))
	}
}

func (s *Server) uploadBroadcastMedia(w http.ResponseWriter, r *http.Request) {
	// 请求体上限：单文件上限 + multipart 头部余量。
	r.Body = http.MaxBytesReader(w, r.Body, broadcastMediaMaxFileBytes+(1<<20))
	if err := r.ParseMultipartForm(broadcastMediaMaxFileBytes); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("上传内容过大或格式不是 multipart/form-data"))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("缺少音频文件"))
		return
	}
	defer file.Close()

	data := make([]byte, 0, 64<<10)
	buffer := make([]byte, 64<<10)
	var total int64
	for {
		n, readErr := file.Read(buffer)
		if n > 0 {
			total += int64(n)
			if total > broadcastMediaMaxFileBytes {
				writeError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("单个音频不能超过 %d MB", broadcastMediaMaxFileBytes>>20))
				return
			}
			data = append(data, buffer[:n]...)
		}
		if readErr != nil {
			break
		}
	}
	name := ""
	if header != nil {
		name = header.Filename
	}
	item, err := s.broadcastMedia.save(name, data)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]interface{}{"item": item})
}

func (s *Server) handleBroadcastMediaItem(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/broadcast/media/")
	id = strings.Trim(id, "/")
	switch r.Method {
	case http.MethodGet:
		file, item, err := s.broadcastMedia.open(id)
		if err != nil {
			handleError(w, err)
			return
		}
		defer file.Close()
		info, statErr := file.Stat()
		if statErr != nil {
			handleError(w, statErr)
			return
		}
		w.Header().Set("Content-Type", "audio/*")
		w.Header().Set("Content-Disposition", "inline; filename=\""+item.Ext+"\"")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, item.Name+item.Ext, info.ModTime(), file)
	case http.MethodPatch:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Name) == "" {
			writeError(w, http.StatusBadRequest, errors.New("请输入音频名称"))
			return
		}
		item, err := s.broadcastMedia.rename(id, body.Name)
		if err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"item": item})
	case http.MethodDelete:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		s.broadcastTasks.refs.Lock()
		defer s.broadcastTasks.refs.Unlock()
		tasks, err := s.broadcastTasks.list(0)
		if err != nil {
			handleError(w, err)
			return
		}
		for _, task := range tasks {
			if broadcastActive(task.Status) && slices.Contains(task.MediaIDs, id) {
				writeError(w, http.StatusConflict, errors.New("未结束的任务正在使用该音频"))
				return
			}
		}
		if err := s.broadcastMedia.remove(id); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, errors.New("不支持的方法"))
	}
}
