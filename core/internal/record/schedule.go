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

// Weekdays 显式拒绝数组中的 null，避免被 JSON 解码为星期日。
type Weekdays []int

func (days *Weekdays) UnmarshalJSON(data []byte) error {
	var values []*int
	if err := json.Unmarshal(data, &values); err != nil {
		return errors.New("星期必须是 0 至 6 的整数")
	}
	*days = nil
	for _, value := range values {
		if value == nil {
			return errors.New("星期不能为空")
		}
		*days = append(*days, *value)
	}
	return nil
}

// SchedulePeriod 使用服务器本地时间，星期日为 0，跨午夜按开始日期选择星期。
type SchedulePeriod struct {
	Days  Weekdays `json:"days"`
	Start string   `json:"start"`
	End   string   `json:"end"`
}

type Schedule struct {
	Continuous bool             `json:"continuous,omitempty"`
	Enabled    bool             `json:"enabled"`
	Periods    []SchedulePeriod `json:"periods,omitempty"`
	// 兼容单时段计划。两种表示互斥，避免更新时意外启用旧时段。
	Days  Weekdays `json:"days,omitempty"`
	Start string   `json:"start,omitempty"`
	End   string   `json:"end,omitempty"`
}

func (s Schedule) periods() []SchedulePeriod {
	if len(s.Periods) != 0 {
		return s.Periods
	}
	return []SchedulePeriod{{Days: s.Days, Start: s.Start, End: s.End}}
}

func (s Schedule) clone() Schedule {
	s.Days = slices.Clone(s.Days)
	s.Periods = slices.Clone(s.Periods)
	for i := range s.Periods {
		s.Periods[i].Days = slices.Clone(s.Periods[i].Days)
	}
	return s
}

func (s Schedule) Validate() error {
	if s.Continuous && !s.Enabled {
		return errors.New("持续录像需要启用计划")
	}
	legacy := len(s.Days) != 0 || s.Start != "" || s.End != ""
	if len(s.Periods) != 0 && legacy {
		return errors.New("请勿同时提交单时段和多时段计划")
	}
	if len(s.Periods) == 0 && !legacy {
		if s.Enabled && !s.Continuous {
			return errors.New("请添加至少一个录像时段")
		}
		return nil
	}
	for i, period := range s.periods() {
		// 旧编辑器允许停用的单时段保留时间、取消勾选全部日期。
		if err := period.validate(s.Enabled || len(s.Periods) != 0); err != nil {
			return fmt.Errorf("第 %d 个时段：%w", i+1, err)
		}
	}
	return nil
}

func (p SchedulePeriod) validate(requireDays bool) error {
	if (requireDays && len(p.Days) == 0) || len(p.Days) > 7 {
		return errors.New("请选择录像日期")
	}
	for i, d := range p.Days {
		if d < 0 || d > 6 || slices.Contains(p.Days[:i], d) {
			return errors.New("星期无效或重复")
		}
	}
	for _, hhmm := range []string{p.Start, p.End} {
		if _, err := time.Parse("15:04", hhmm); err != nil || len(hhmm) != 5 {
			return errors.New("请选择有效的开始和结束时间")
		}
	}
	return nil
}

func (s Schedule) active(now time.Time) bool {
	if !s.Enabled || s.Continuous {
		return s.Enabled
	}
	clock, today := now.Format("15:04"), int(now.Weekday())
	for _, p := range s.periods() {
		day := today
		if p.Start < p.End {
			if clock < p.Start || clock >= p.End {
				continue
			}
		} else if clock < p.End {
			day = (today + 6) % 7
		} else if clock < p.Start {
			continue
		}
		if slices.Contains(p.Days, day) {
			return true
		}
	}
	return false
}

// 仅手动停止时合并相交和相接的时段，常规轮询只需判断当前是否命中。
func (s Schedule) endOfWindow(now time.Time) time.Time {
	if !s.active(now) {
		return now
	}
	at := func(offset int, clock string) time.Time {
		t, _ := time.Parse("15:04", clock)
		return time.Date(now.Year(), now.Month(), now.Day()+offset, t.Hour(), t.Minute(), 0, 0, now.Location())
	}
	if s.Continuous {
		return at(1, "00:00")
	}
	periods := slices.Clone(s.periods())
	slices.SortFunc(periods, func(a, b SchedulePeriod) int { return strings.Compare(a.Start, b.Start) })
	end := now
	// 昨日开始的跨夜时段也可能覆盖当前时间。按日历推进，不假定每天恰好 24 小时。
	for day := -1; day <= 7; day++ {
		weekday := (int(now.Weekday()) + day + 7) % 7
		for _, p := range periods {
			if !slices.Contains(p.Days, weekday) {
				continue
			}
			if at(day, p.Start).After(end) {
				return end
			}
			last := day
			if p.End <= p.Start {
				last++
			}
			if until := at(last, p.End); until.After(end) {
				end = until
				if len(periods) == 1 {
					return end // 保留单时段按本次结束时间恢复的语义
				}
			}
		}
	}
	// 整周无间隔的计划同持续录像，避免无限暂停。
	return at(1, "00:00")
}

func (r *Recorder) Schedule(id string) Schedule {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.schedules[id].clone()
}

func (r *Recorder) SetPlan(plan model.RecordingPlan) {
	plan.DeviceID = strings.TrimSpace(plan.DeviceID)
	if !validDeviceID(plan.DeviceID) {
		return
	}
	r.mu.Lock()
	r.plans[plan.DeviceID] = plan
	if !plan.Audio {
		delete(r.audioWarnings, plan.DeviceID)
	}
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
	file := settingsFile + ".recording.json"
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		r.plansFile = file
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
		if err := p.Schedule.Validate(); err != nil {
			return fmt.Errorf("录像计划配置无效：%w", err)
		}
		if p.RetentionDays < 0 || p.MaxBytes < 0 || !validProfile(p.Profile) || !p.ValidTimes() {
			return errors.New("录像计划配置无效")
		}
	}
	// 整个文件验证通过后再切换，避免后面的无效计划导致部分设备提前生效。
	r.plansFile = file
	for _, p := range stored {
		if _, ok := r.plans[p.DeviceID]; !ok {
			continue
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
	defer r.RefreshBuffers()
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
	if plan.RetentionDays < 0 || plan.MaxBytes < 0 || !validProfile(plan.Profile) || !plan.ValidTimes() {
		r.mu.Unlock()
		return model.ErrUnsupported
	}
	oldSchedule := r.schedules[id]
	if schedule != nil {
		if err := schedule.Validate(); err != nil {
			r.mu.Unlock()
			return fmt.Errorf("%w: %s", model.ErrUnsupported, err)
		}
		r.schedules[id] = schedule.clone()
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
	if !plan.Audio {
		delete(r.audioWarnings, id)
	}
	// FFmpeg 运行中不能切换音轨、输入或分片时长。先封口，再按新计划重新调度。
	mediaChanged := old.Audio != plan.Audio || (old.Profile == "sub") != (plan.Profile == "sub") ||
		old.SegmentMinutes != plan.SegmentMinutes
	if item := r.active[id]; item != nil && (!plan.Enabled || (item.kind == "motion" && plan.DisableEvents) || (old.Audio && !plan.Audio) || (item.kind == "schedule" && (mediaChanged || !r.schedules[id].active(time.Now())))) {
		item.cancel()
		r.mu.Unlock()
		<-item.done
	} else {
		r.mu.Unlock()
	}
	select {
	case r.planChanged <- struct{}{}:
	default:
	}
	return nil
}

func (r *Recorder) DeletePlan(id string) error {
	defer r.RefreshBuffers()
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.plans, id)
	delete(r.schedules, id)
	delete(r.pausedUntil, id)
	delete(r.failures, id)
	delete(r.audioWarnings, id)
	if err := r.persistLocked(); err != nil {
		return errors.New("无法清除已删除设备的录像计划")
	}
	return nil
}

// reconcile 只管理自动任务，定时窗口结束不会打断手动录像。
func (r *Recorder) reconcile(ctx context.Context, now time.Time) {
	defer r.refreshBuffers(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, item := range r.active {
		// 仅事后录像已用同一设备策略写入，延续现有进程以避免时段开始时断流。
		if item.kind == "motion" && !item.expired && r.allowedLocked(id, "schedule", now) {
			item.kind = "schedule"
			item.takenOver = true
			item.deadline = time.Time{}
		}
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
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			r.ForceStopAll()
			return
		case <-r.planChanged:
		case <-timer.C:
		}
		r.reconcile(ctx, time.Now())
		// 对齐服务器当地时间的分钟边界，保留 5 秒健康轮询作为断流恢复。
		now := time.Now()
		timer.Reset(min(5*time.Second, time.Minute-time.Duration(now.Second())*time.Second-time.Duration(now.Nanosecond())))
	}
}
