package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"camera-hub/internal/model"
)

// Schedule 使用服务端本地时间，星期日为 0。跨午夜时，星期以开始日期为准。
type Schedule struct {
	Continuous bool   `json:"continuous,omitempty"`
	Enabled    bool   `json:"enabled"`
	Days       []int  `json:"days"`
	Start      string `json:"start"`
	End        string `json:"end"`
}

func (s Schedule) Validate() error {
	if s.Continuous && !s.Enabled {
		return errors.New("持续录像需要启用计划")
	}
	if (!s.Enabled || s.Continuous) && len(s.Days) == 0 && s.Start == "" && s.End == "" {
		return nil
	}
	if (s.Enabled && len(s.Days) == 0) || len(s.Days) > 7 {
		return errors.New("请选择录像日期")
	}
	for i, d := range s.Days {
		if d < 0 || d > 6 || slices.Contains(s.Days[:i], d) {
			return errors.New("星期无效或重复")
		}
	}
	for _, hhmm := range []string{s.Start, s.End} {
		if _, err := time.Parse("15:04", hhmm); err != nil || len(hhmm) != 5 {
			return errors.New("请选择有效的开始和结束时间")
		}
	}
	return nil
}

func (s Schedule) active(now time.Time) bool {
	if !s.Enabled {
		return false
	}
	if s.Continuous {
		return true
	}
	clock := now.Format("15:04")
	if s.Start < s.End {
		if clock < s.Start || clock >= s.End {
			return false
		}
	} else if clock < s.End {
		now = now.AddDate(0, 0, -1)
	} else if clock < s.Start {
		return false
	}
	return slices.Contains(s.Days, int(now.Weekday()))
}

func (s Schedule) endOfWindow(now time.Time) time.Time {
	if !s.active(now) {
		return now
	}
	if s.Continuous {
		return time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	}
	end, _ := time.Parse("15:04", s.End)
	if now.Format("15:04") >= s.End {
		now = now.AddDate(0, 0, 1)
	}
	return time.Date(now.Year(), now.Month(), now.Day(), end.Hour(), end.Minute(), 0, 0, now.Location())
}

func (r *Recorder) Schedule(id string) Schedule {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.schedules[id]
	s.Days = slices.Clone(s.Days)
	return s
}

func (r *Recorder) SetPlan(plan model.RecordingPlan) {
	plan.DeviceID = strings.TrimSpace(plan.DeviceID)
	if !validDeviceID(plan.DeviceID) {
		return
	}
	r.mu.Lock()
	r.plans[plan.DeviceID] = plan
	r.mu.Unlock()
	if !plan.Enabled {
		r.StopInternal(plan.DeviceID)
	}
}

func (r *Recorder) Plan(id string) (model.RecordingPlan, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	plan, ok := r.plans[id]
	return plan, ok
}

func (r *Recorder) Plans() []model.RecordingPlan {
	r.mu.Lock()
	defer r.mu.Unlock()
	plans := make([]model.RecordingPlan, 0, len(r.plans))
	for _, plan := range r.plans {
		plans = append(plans, plan)
	}
	return plans
}

type savedPlan struct {
	model.RecordingPlan
	Schedule Schedule `json:"schedule"`
}

// LoadPlans 在 Hub 初始化完设备后恢复人工设置。总开关仍从关闭状态启动。
func (r *Recorder) LoadPlans(settingsFile string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if settingsFile == "" || strings.HasPrefix(settingsFile, "<") {
		settingsFile = "settings.json"
	}
	r.plansFile = settingsFile + ".recording.json"
	data, err := os.ReadFile(r.plansFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return errors.New("无法读取录像计划文件")
	}
	var stored []savedPlan
	if json.Unmarshal(data, &stored) != nil {
		return errors.New("录像计划文件格式错误")
	}
	for _, p := range stored {
		if _, ok := r.plans[p.DeviceID]; !ok {
			continue
		}
		if p.Schedule.Validate() != nil || p.RetentionDays < 0 || p.MaxBytes < 0 || !validProfile(p.Profile) {
			return errors.New("录像计划配置无效")
		}
		if !r.config.Audio {
			p.Audio = false
		}
		r.plans[p.DeviceID] = p.RecordingPlan
		r.schedules[p.DeviceID] = p.Schedule
	}
	return nil
}

func (r *Recorder) persistLocked() error {
	if r.plansFile == "" {
		return nil
	}
	data := make([]savedPlan, 0, len(r.plans))
	for _, p := range r.plans {
		if p.TemporaryAudio {
			p.Audio = false
		}
		data = append(data, savedPlan{p, r.schedules[p.DeviceID]})
	}
	dir := filepath.Dir(r.plansFile)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".recording-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), r.plansFile)
}

// SavePlan 与配置持久化一起提交。磁盘写入失败时保留旧值。
func (r *Recorder) SavePlan(plan model.RecordingPlan, schedule *Schedule) error {
	id := plan.DeviceID
	r.mu.Lock()
	old, exists := r.plans[id]
	if !exists || !validDeviceID(id) {
		r.mu.Unlock()
		return model.ErrNotFound
	}
	if r.safety.Snapshot().SafetyStopped || (plan.Audio && !r.config.Audio && !plan.TemporaryAudio) {
		r.mu.Unlock()
		return model.ErrDisabled
	}
	if plan.RetentionDays < 0 || plan.MaxBytes < 0 || !validProfile(plan.Profile) {
		r.mu.Unlock()
		return model.ErrUnsupported
	}
	oldSchedule := r.schedules[id]
	if schedule != nil {
		if err := schedule.Validate(); err != nil {
			r.mu.Unlock()
			return fmt.Errorf("%w: %s", model.ErrUnsupported, err)
		}
		s := *schedule
		s.Days = slices.Clone(schedule.Days)
		r.schedules[id] = s
	}
	r.plans[id] = plan
	if err := r.persistLocked(); err != nil {
		r.plans[id], r.schedules[id] = old, oldSchedule
		r.mu.Unlock()
		return errors.New("录像计划保存失败，请检查设置目录权限")
	}
	if schedule != nil {
		delete(r.pausedUntil, id)
	}
	if item := r.active[id]; item != nil && (!plan.Enabled || (item.kind == "motion" && plan.DisableEvents) || (old.Audio && !plan.Audio) || (item.kind == "schedule" && !r.schedules[id].active(time.Now()))) {
		item.cancel()
		r.mu.Unlock()
		<-item.done
		return nil
	}
	r.mu.Unlock()
	return nil
}

func (r *Recorder) DeletePlan(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.plans, id)
	delete(r.schedules, id)
	delete(r.pausedUntil, id)
	delete(r.failures, id)
	if err := r.persistLocked(); err != nil {
		return errors.New("无法清除已删除设备的录像计划")
	}
	return nil
}

// reconcile 只管理自动任务，定时窗口结束不会打断手动录像。
func (r *Recorder) reconcile(ctx context.Context, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, item := range r.active {
		if !r.allowedLocked(id, item.kind, now) {
			item.cancel()
		}
	}
	for id, s := range r.schedules {
		if !s.Enabled || r.active[id] != nil || !r.allowedLocked(id, "schedule", now) {
			continue
		}
		go func() { _ = r.start(ctx, id, RecordOptions{}, "schedule") }()
	}
}

func (r *Recorder) runSchedules(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			r.ForceStopAll()
			return
		case now := <-ticker.C:
			r.reconcile(ctx, now)
		}
	}
}
