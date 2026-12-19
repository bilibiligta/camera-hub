package record

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
)

type recordedFile struct {
	path    string
	modTime time.Time
	size    int64
}

// RecordingInfo 是录像文件列表项，供 Web UI 展示。不含任何媒体内容。
type RecordingInfo struct {
	DeviceID   string    `json:"device_id"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

// ListRecordings 列出本地录像文件。目录结构为 <dir>/<device_id>/<timestamp>.mp4。
func ListRecordings(dir string) ([]RecordingInfo, error) {
	out := make([]RecordingInfo, 0)
	if dir == "" {
		return out, nil
	}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		out = append(out, RecordingInfo{
			DeviceID:   filepath.Base(filepath.Dir(path)),
			Name:       entry.Name(),
			Size:       info.Size(),
			ModifiedAt: info.ModTime(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ModifiedAt.After(out[j].ModifiedAt)
	})
	return out, nil
}

// StorageInfo 是录像目录占用概况。使用文件总大小而非整盘容量，避免平台相关系统调用。
type StorageInfo struct {
	UsedBytes  int64 `json:"used_bytes"`
	QuotaBytes int64 `json:"quota_bytes"`
	FileCount  int   `json:"file_count"`
}

// storageUsageCache 缓存目录统计结果，避免页面每次加载都递归遍历录像目录。
// 录像目录常位于 NAS（SMB/NFS），每个 stat 都是网络往返；文件多时遍历可达数秒，
// 会拖垮前端 5 秒的加载超时。缓存按目录路径隔离，30 秒内复用。
var storageUsageCache = struct {
	sync.Mutex
	entries map[string]storageUsageEntry
}{entries: make(map[string]storageUsageEntry)}

type storageUsageEntry struct {
	info      StorageInfo
	expireAt  time.Time
}

const storageUsageTTL = 30 * time.Second

// walkStorageUsage 实际递归统计目录；供缓存未命中时调用。
func walkStorageUsage(dir string) (used int64, count int) {
	if dir == "" {
		return 0, 0
	}
	_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			used += info.Size()
			count++
		}
		return nil
	})
	return used, count
}

// StorageUsage 统计录像目录已用空间与配置配额。
// 结果按目录缓存 30 秒：页面加载可能同时请求 /record/storage 与每台设备的
// /record/policies，缓存保证同一目录只遍历一次，避免 NAS 上的 stat 风暴。
func StorageUsage(dir string, maxGB int) StorageInfo {
	storageUsageCache.Lock()
	defer storageUsageCache.Unlock()
	quota := int64(maxGB) * 1024 * 1024 * 1024
	if entry, ok := storageUsageCache.entries[dir]; ok && time.Now().Before(entry.expireAt) {
		// 配额可能变化，始终用当前 maxGB 覆盖，只复用遍历得到的 used/count。
		entry.info.QuotaBytes = quota
		storageUsageCache.entries[dir] = entry
		return entry.info
	}
	used, count := walkStorageUsage(dir)
	info := StorageInfo{UsedBytes: used, QuotaBytes: quota, FileCount: count}
	storageUsageCache.entries[dir] = storageUsageEntry{info: info, expireAt: time.Now().Add(storageUsageTTL)}
	return info
}

// InvalidateStorageUsage 在录像写入/删除后主动失效缓存，避免占用数滞后。
func InvalidateStorageUsage(dir ...string) {
	storageUsageCache.Lock()
	defer storageUsageCache.Unlock()
	if len(dir) == 0 {
		storageUsageCache.entries = make(map[string]storageUsageEntry)
		return
	}
	for _, d := range dir {
		delete(storageUsageCache.entries, d)
	}
}

// ApplyRetention 按保留天数与容量上限清理录像文件。
// 先按天数删除，再按容量从最旧开始循环覆盖，直到不超过配额。
func ApplyRetention(dir string, days int, maxBytes int64) error {
	if dir == "" {
		return nil
	}
	entries := make([]recordedFile, 0)
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil // 忽略单个不可读文件，避免中断整体清理
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		entries = append(entries, recordedFile{path: path, modTime: info.ModTime(), size: info.Size()})
		return nil
	})
	if err != nil {
		return err
	}
	if days > 0 {
		cutoff := time.Now().AddDate(0, 0, -days)
		kept := make([]recordedFile, 0, len(entries))
		for _, item := range entries {
			if item.modTime.Before(cutoff) {
				_ = os.Remove(item.path)
				continue
			}
			kept = append(kept, item)
		}
		entries = kept
	}
	if maxBytes > 0 {
		var total int64
		for _, item := range entries {
			total += item.size
		}
		if total > maxBytes {
			sort.Slice(entries, func(i, j int) bool {
				return entries[i].modTime.Before(entries[j].modTime)
			})
			for _, item := range entries {
				if total <= maxBytes {
					break
				}
				if err := os.Remove(item.path); err == nil {
					total -= item.size
				}
			}
		}
	}
	return nil
}

// StartRetentionLoop 在后台定期执行保留策略。
func StartRetentionLoop(ctx context.Context, recorder *Recorder, safety *control.SafetyState, config model.RecordConfig) {
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// 安全停或录像总开关关闭时不执行清理，符合"停用"语义。
				if !safety.RecordEnabled() {
					continue
				}
				// 每摄像头独立保留策略：计划优先，未配置时回退到全局值。
				for _, plan := range recorder.Plans() {
					if !plan.Enabled {
						continue
					}
					days := plan.RetentionDays
					if days <= 0 {
						days = config.Days
					}
					maxBytes := plan.MaxBytes
					if maxBytes <= 0 {
						maxBytes = int64(config.MaxGB) * 1024 * 1024 * 1024
					}
					_ = ApplyRetention(filepath.Join(config.Dir, plan.DeviceID), days, maxBytes)
				}
			}
		}
	}()
}

// MotionRecordSupervisor 落实"移动侦测录像"：事件只触发本地录像，绝不驱动云台或对讲。
type MotionRecordSupervisor struct {
	recorder *Recorder
	safety   *control.SafetyState
	config   model.RecordConfig

	mu     sync.Mutex
	lastAt map[string]time.Time
}

// NewMotionRecordSupervisor 构造移动侦测录像管理器。
func NewMotionRecordSupervisor(recorder *Recorder, safety *control.SafetyState, config model.RecordConfig) *MotionRecordSupervisor {
	return &MotionRecordSupervisor{
		recorder: recorder,
		safety:   safety,
		config:   config,
		lastAt:   make(map[string]time.Time),
	}
}

// Run 消费事件流。仅处理 motion/human 事件，且必须自动化显式启用。
func (m *MotionRecordSupervisor) Run(ctx context.Context, events <-chan model.Event) {
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			if event.Type != model.EventMotion && event.Type != model.EventHuman {
				continue
			}
			if !m.safety.AutomationEnabled() || !m.safety.RecordEnabled() {
				continue
			}
			// 通知/动作限流，避免高频事件反复启停录像。
			cooldown := time.Duration(m.config.MotionRecordSeconds) * time.Second
			if cooldown <= 0 {
				cooldown = 30 * time.Second
			}
			now := time.Now()
			m.mu.Lock()
			if last, exists := m.lastAt[event.DeviceID]; exists && now.Sub(last) < cooldown {
				m.mu.Unlock()
				continue
			}
			m.lastAt[event.DeviceID] = now
			m.mu.Unlock()

			duration := time.Duration(m.config.MotionRecordSeconds) * time.Second
			if duration <= 0 {
				duration = 30 * time.Second
			}
			// 仅内部录像路径：不调用 PTZ/Talk，也不构造人工会话。
			_ = m.recorder.StartInternal(ctx, event.DeviceID, RecordOptions{Duration: duration, Audio: false})
		}
	}
}
