package record

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
)

// 兼容既有时间戳文件。新录像增加随机会话标识和分片号，避免同秒启动相互覆盖。
var segmentName = regexp.MustCompile(`^[0-9]{8}_[0-9]{6}(_[A-Za-z2-7]{12}_[0-9]{6,})?\.mp4$`)

func validDeviceID(id string) bool {
	return filepath.IsLocal(id) && !strings.HasPrefix(id, ".") && strings.TrimSpace(id) == id &&
		!strings.HasSuffix(id, ".") && !strings.ContainsAny(id, "/\\:\x00")
}

func prepareDirectory(dir, id string) (string, error) {
	if strings.TrimSpace(dir) == "" || !validDeviceID(id) {
		return "", errors.New("录像目录配置无效")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", errors.New("无法创建录像根目录")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", errors.New("无法打开录像根目录")
	}
	defer root.Close()
	if err := root.Mkdir(id, 0700); err != nil && !os.IsExist(err) {
		return "", errors.New("无法创建设备录像目录")
	}
	info, err := root.Lstat(id)
	if err != nil || !info.IsDir() {
		return "", errors.New("设备录像目录不可用")
	}
	return filepath.Join(dir, id), nil
}

// deviceRoot 只允许录像根目录下的直接子目录，拒绝符号链接和目录跳转。
func deviceRoot(dir, id string) (*os.Root, error) {
	if !validDeviceID(id) {
		return nil, model.ErrNotFound
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, model.ErrNotFound
	}
	defer root.Close()
	info, err := root.Lstat(id)
	if err != nil || !info.IsDir() {
		return nil, model.ErrNotFound
	}
	child, err := root.OpenRoot(id)
	if err != nil {
		return nil, model.ErrNotFound
	}
	return child, nil
}

func recordingFile(dir, id, name string) (*os.Root, os.FileInfo, error) {
	if !segmentName.MatchString(name) {
		return nil, nil, model.ErrNotFound
	}
	root, err := deviceRoot(dir, id)
	if err != nil {
		return nil, nil, err
	}
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		root.Close()
		return nil, nil, model.ErrNotFound
	}
	return root, info, nil
}

func OpenRecording(dir, id, name string) (*os.File, error) {
	root, info, err := recordingFile(dir, id, name)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		return nil, model.ErrNotFound
	}
	if actual, err := f.Stat(); err != nil || !os.SameFile(info, actual) {
		f.Close()
		return nil, model.ErrNotFound
	}
	return f, nil
}

func (r *Recorder) DeleteRecording(id, name string) error {
	dir := r.Config().Dir
	root, _, err := recordingFile(dir, id, name)
	if err != nil {
		return err
	}
	defer root.Close()
	if r.IsWriting(dir, id, name) {
		return model.ErrConflict
	}
	if err := root.Remove(name); err != nil {
		return errors.New("无法删除该录像")
	}
	InvalidateStorageUsage(dir, filepath.Join(dir, id))
	return nil
}

type RecordingInfo struct {
	DeviceID   string    `json:"device_id"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

func segments(root *os.Root, id string, visitBuffer func(string)) ([]RecordingInfo, error) {
	files, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer files.Close()
	entries, err := files.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var out []RecordingInfo
	for _, e := range entries {
		if visitBuffer != nil && e.IsDir() && eventDirName(e.Name()) {
			visitBuffer(e.Name())
			continue
		}
		if !segmentName.MatchString(e.Name()) || !e.Type().IsRegular() {
			continue
		}
		info, err := root.Lstat(e.Name())
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		out = append(out, RecordingInfo{DeviceID: id, Name: e.Name(), Size: info.Size(), ModifiedAt: info.ModTime()})
	}
	return out, nil
}

func ListRecordings(dir string) ([]RecordingInfo, error) {
	out := make([]RecordingInfo, 0)
	if dir == "" {
		return out, nil
	}
	dirs, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, errors.New("无法读取录像目录")
	}
	for _, d := range dirs {
		if !d.IsDir() || !validDeviceID(d.Name()) {
			continue
		}
		child, err := deviceRoot(dir, d.Name())
		if err != nil {
			continue
		}
		files, err := segments(child, d.Name(), nil)
		child.Close()
		if err != nil {
			return nil, errors.New("读取设备录像目录失败")
		}
		for _, f := range files {
			if f.Size > 0 {
				out = append(out, f)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ModifiedAt.After(out[j].ModifiedAt) })
	return out, nil
}

// StorageInfo 是录像目录占用概况。使用文件总大小而非整盘容量，避免平台相关系统调用。
type StorageInfo struct {
	UsedBytes  int64 `json:"used_bytes"`
	QuotaBytes int64 `json:"quota_bytes"`
	FileCount  int   `json:"file_count"`
	// 均为 used_bytes 的子集。后者仅含确认过期且已释放租约的仅事后原片。
	PostBytes       int64 `json:"post_bytes,omitempty"`
	OrphanPostBytes int64 `json:"orphan_post_bytes,omitempty"`
}

// storageUsageCache 缓存目录统计结果，避免页面每次加载都递归遍历录像目录。
// 录像目录常位于 NAS（SMB/NFS），每个 stat 都是网络往返；文件多时遍历可达数秒，
// 会拖垮前端 5 秒的加载超时。缓存按目录路径隔离，30 秒内复用。
var storageUsageCache = struct {
	sync.Mutex
	entries map[string]*storageUsageEntry
}{entries: make(map[string]*storageUsageEntry)}

type storageUsageEntry struct {
	info     StorageInfo
	expireAt time.Time
	ready    chan struct{}
}

const storageUsageTTL = 30 * time.Second

func abandonedPostDir(dir string, cutoff time.Time) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !info.ModTime().Before(cutoff) {
		return false
	}
	guard, err := root.Lstat(eventLockName)
	if err != nil {
		return false
	}
	lease := staleLease(root, guard, cutoff)
	if lease == nil {
		return false
	}
	_ = lease.Close()
	return true
}

func walkStorageUsage(dir string) (usage StorageInfo) {
	if dir == "" {
		return usage
	}
	cutoff := time.Now().Add(-orphanAge)
	posts := make(map[string]bool)
	_ = filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() || !e.Type().IsRegular() {
			return nil
		}
		// WalkDir 按文件名排序，.post 先于 part*.mp4。复用本次遍历，不逐分片访问锁。
		if e.Name() == postMarker {
			parent := filepath.Dir(path)
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() && info.Size() == 0 && eventDirName(filepath.Base(parent)) {
				posts[parent] = info.ModTime().Before(cutoff) && abandonedPostDir(parent, cutoff)
			}
			return nil
		}
		if !strings.HasSuffix(e.Name(), ".mp4") {
			return nil
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			usage.UsedBytes += info.Size()
			usage.FileCount++
			if stale, ok := posts[filepath.Dir(path)]; ok && partName.MatchString(e.Name()) {
				usage.PostBytes += info.Size()
				if stale && info.ModTime().Before(cutoff) {
					usage.OrphanPostBytes += info.Size()
				}
			}
		}
		return nil
	})
	return usage
}

// StorageUsage 只合并同一目录的并发查询。目录遍历期间不持锁，慢速 NAS 不会阻塞停录。
func StorageUsage(dir string, maxGB int) StorageInfo {
	storageUsageCache.Lock()
	entry := storageUsageCache.entries[dir]
	if entry != nil && (entry.expireAt.IsZero() || time.Now().Before(entry.expireAt)) {
		storageUsageCache.Unlock()
		<-entry.ready
	} else {
		entry = &storageUsageEntry{ready: make(chan struct{})}
		storageUsageCache.entries[dir] = entry
		storageUsageCache.Unlock()
		entry.info = walkStorageUsage(dir)
		storageUsageCache.Lock()
		entry.expireAt = time.Now().Add(storageUsageTTL)
		close(entry.ready)
		storageUsageCache.Unlock()
	}
	info := entry.info
	info.QuotaBytes = int64(maxGB) * 1024 * 1024 * 1024
	return info
}

func InvalidateStorageUsage(dir ...string) {
	storageUsageCache.Lock()
	defer storageUsageCache.Unlock()
	if len(dir) == 0 {
		clear(storageUsageCache.entries)
	}
	for _, d := range dir {
		delete(storageUsageCache.entries, d)
	}
}

// ApplyRetention 只清理指定设备目录内平台命名的 MP4，不进入子目录。
func ApplyRetention(dir string, days int, maxBytes int64) error {
	return applyRetention(dir, days, maxBytes, nil)
}

func applyRetention(dir string, days int, maxBytes int64, writing func(string) bool) error {
	return maintainDirectory(dir, days, maxBytes, writing, nil)
}

func maintainDirectory(dir string, days int, maxBytes int64, writing func(string) bool, enabled func() bool) error {
	if dir == "" {
		return nil
	}
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.IsDir() {
		return errors.New("设备录像目录不可用")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	removed := false
	var visitBuffer func(string)
	if enabled != nil {
		before := time.Now().Add(-orphanAge)
		visitBuffer = func(name string) {
			if enabled() && removeEventDir(root, name, before, nil) {
				removed = true
			}
		}
	}
	files, err := segments(root, filepath.Base(dir), visitBuffer)
	if err != nil {
		return err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].ModifiedAt.Before(files[j].ModifiedAt) })
	var total int64
	for _, f := range files {
		total += f.Size
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	var failure error
	for _, f := range files {
		if (days <= 0 || !f.ModifiedAt.Before(cutoff)) && (maxBytes <= 0 || total <= maxBytes) {
			break
		}
		if writing != nil && writing(f.Name) {
			continue
		}
		if err := root.Remove(f.Name); err != nil {
			failure = errors.New("清理录像失败")
			continue
		}
		total -= f.Size
		removed = true
	}
	if removed {
		InvalidateStorageUsage(dir, filepath.Dir(dir))
	}
	return failure
}

func (r *Recorder) cleanup() {
	config := r.Config()
	if strings.TrimSpace(config.Dir) == "" {
		return
	}
	for _, plan := range r.Plans() {
		if !r.safety.RecordEnabled() {
			return
		}
		if !plan.Enabled || !validDeviceID(plan.DeviceID) {
			continue
		}
		days, maxBytes := plan.RetentionDays, plan.MaxBytes
		if days <= 0 {
			days = config.Days
		}
		if maxBytes <= 0 {
			maxBytes = int64(config.MaxGB) * 1024 * 1024 * 1024
		}
		_ = maintainDirectory(filepath.Join(config.Dir, plan.DeviceID), days, maxBytes, func(name string) bool {
			return !r.safety.RecordEnabled() || r.IsWriting(config.Dir, plan.DeviceID, name)
		}, r.safety.RecordEnabled)
	}
}

func StartRetentionLoop(ctx context.Context, r *Recorder, _ *control.SafetyState, _ model.RecordConfig) {
	go r.runSchedules(ctx)
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.cleanup()
			}
		}
	}()
}

type MotionRecordSupervisor struct {
	recorder *Recorder
	safety   *control.SafetyState
	duration time.Duration
}

func NewMotionRecordSupervisor(recorder *Recorder, safety *control.SafetyState, config model.RecordConfig) *MotionRecordSupervisor {
	duration := time.Duration(config.MotionRecordSeconds) * time.Second
	if duration <= 0 {
		duration = 30 * time.Second
	}
	return &MotionRecordSupervisor{recorder, safety, duration}
}

// 首条事件可能赶在定时录像或上次事件封口之前。只等本设备的旧任务，
// 不阻塞其他设备，也不允许暂停中的定时或持续录像被事件重新拉起。
func (r *Recorder) eventHandoff(id string, duration time.Duration) (<-chan struct{}, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if !r.allowedLocked(id, "motion", now) {
		return nil, false
	}
	item := r.active[id]
	if item != nil && (item.kind == "schedule" || (item.kind == "motion" && item.expired)) {
		item.cancel()
		return item.done, true
	}
	// 在同一把锁下判断封口与续期，避免计时器在两步之间取消任务。
	if item != nil && item.kind == "motion" && duration > 0 && !item.deadline.IsZero() {
		if until := now.Add(duration); until.After(item.deadline) {
			item.deadline = until
		}
		return nil, false
	}
	return nil, true
}

// Run 只在启动成功后开始冷却。特殊提醒必须由用户对该设备单独允许本地录像。
func (m *MotionRecordSupervisor) Run(ctx context.Context, events <-chan model.Event) {
	type completion struct {
		id      string
		success bool
	}
	completed := make(chan completion)
	sealed := make(chan string)
	waiting := make(map[string]model.EventType)
	pending := make(map[string]bool)
	lastAt := make(map[string]time.Time)
	workers, cancel := context.WithCancel(ctx)
	defer cancel()
	for {
		var event model.Event
		select {
		case <-ctx.Done():
			return
		case done := <-completed:
			delete(pending, done.id)
			if done.success {
				lastAt[done.id] = time.Now()
			}
			continue
		case id := <-sealed:
			event = model.Event{DeviceID: id, Type: waiting[id]}
			delete(waiting, id)
			delete(lastAt, id)
		case next, ok := <-events:
			if !ok {
				return
			}
			event = next
		}
		if !m.safety.AutomationEnabled() || !m.safety.RecordEnabled() {
			continue
		}
		id := event.DeviceID
		plan, exists := m.recorder.Plan(id)
		if !exists || !plan.AllowsEventRecording(event.Type) {
			continue
		}
		if _, ok := waiting[id]; ok {
			waiting[id] = event.Type
			continue
		}
		duration := m.duration
		if plan.EventWindowEnabled {
			plan = plan.DefaultEventWindow()
			duration = time.Duration(plan.EventPostSeconds) * time.Second
			if plan.EventPreSeconds > 0 {
				duration = 0
			}
		}
		if done, allowed := m.recorder.eventHandoff(id, duration); !allowed {
			continue
		} else if done != nil {
			waiting[id] = event.Type
			go func() {
				select {
				case <-workers.Done():
					return
				case <-done:
				}
				select {
				case <-workers.Done():
				case sealed <- id:
				}
			}()
			continue
		}
		if plan.EventWindowEnabled && plan.EventPreSeconds > 0 {
			m.recorder.triggerWindow(ctx, id, time.Now())
			continue
		}
		if pending[id] || time.Since(lastAt[id]) < duration {
			continue
		}
		// 每台设备至多有一个启动任务，离线设备等待首帧期间其他设备仍可响应。
		pending[id] = true
		go func() {
			err := m.recorder.StartInternal(workers, id, RecordOptions{Duration: duration})
			select {
			case completed <- completion{id, err == nil}:
			case <-workers.Done():
			}
		}()
	}
}

// DeviceUsage 只统计校验过的设备子目录。
func (r *Recorder) DeviceUsage(id string) StorageInfo {
	dir := r.Config().Dir
	root, err := deviceRoot(dir, id)
	if err != nil {
		return StorageInfo{}
	}
	root.Close()
	return StorageUsage(filepath.Join(dir, id), 0)
}
