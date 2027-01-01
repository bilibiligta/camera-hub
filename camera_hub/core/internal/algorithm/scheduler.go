package algorithm

import (
	"context"
	"errors"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"camera-hub/internal/model"
)

// 只向调度器暴露媒体注册、事件和本地中继地址，不提供设备控制接口。
type EventSource interface {
	Events(context.Context) (<-chan model.Event, error)
}

type Source interface {
	EventSource
	StreamURL(context.Context) (string, error)
}

type Relay interface {
	RelayURL(string) (string, error)
}

type localProvider interface {
	MediaInput(context.Context, string) (string, error)
}

type Input struct {
	Device  *model.Device
	Adapter Source
	Relay   Relay
}

var deviceIDPattern = regexp.MustCompile("^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,95}$")

type jobKind uint8

const (
	deviceEvents jobKind = iota
	localAnalysis
	plugin
)

type jobKey struct {
	kind jobKind
	id   string
	name string
}

// 只保存工作所需的不可变快照，避免运行期间再读取 Hub 的设备表。
type jobSpec struct {
	events    EventSource
	adapter   Source
	relay     Relay
	modelName string
	threshold float64
	detector  Detector
	device    model.Device
}

type job struct {
	spec   jobSpec
	parent <-chan struct{}
	out    chan<- model.Event
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	// 仅当前订阅中经校验的设备事件，可用于暂停同类本地补充。由 Registry.mu 保护。
	samples  map[string]time.Time // successful samples, guarded by Registry.mu
	observed map[model.EventType]bool
	epoch    uint64
}

// Sync 按设备差异调度。原生订阅和已选本地检测独立于联动，安全停止仍优先。
// Hub 在自动化开关、设备和算法设置变化后调用；返回时被移除任务已退出。
func (r *Registry) Sync(ctx context.Context, inputs map[string]Input, cfg model.AlgorithmConfig, out chan<- model.Event) {
	r.update.Lock()
	defer r.update.Unlock()
	r.RefreshCoverage()
	covered := r.gbMotionCoverage(inputs)
	cfg = model.NormalizeAlgorithm(cfg)
	local := r.Enabled() && cfg.Enabled
	wanted := make(map[jobKey]jobSpec)
	for id, in := range inputs {
		d := in.Device
		if d == nil || !d.Enabled || d.ID != id || !deviceIDPattern.MatchString(id) || !d.Protocol.Valid() || in.Adapter == nil {
			continue
		}
		if d.Capabilities.Events && d.Protocol.SupportsEventSubscription() {
			wanted[jobKey{kind: deviceEvents, id: id}] = jobSpec{
				events: in.Adapter, device: model.Device{Protocol: d.Protocol},
			}
		}
		_, native := in.Adapter.(localProvider)
		if !local || (in.Relay == nil && !native) || strings.Contains(","+cfg.Paused+",", ","+id+",") {
			continue
		}
		var video []string
		for _, modelName := range cfg.ModelsFor(*d) {
			if modelName == "local-motion" && covered[id] {
				continue
			}
			if !model.RequiresAudio(modelName) {
				if modelName == "local-motion" || os.Getenv("CAMERA_HUB_VISION_SOCKET") != "" {
					video = append(video, modelName)
				}
				continue
			}
			if modelName == "local-cry" && os.Getenv("CAMERA_HUB_CRY_SOCKET") == "" {
				continue
			}
			wanted[jobKey{kind: localAnalysis, id: id, name: modelName}] = jobSpec{
				adapter: in.Adapter, relay: in.Relay, modelName: modelName, threshold: cfg.Confidence,
			}
		}
		if len(video) > 0 {
			slices.Sort(video)
			wanted[jobKey{kind: localAnalysis, id: id, name: "video"}] = jobSpec{
				adapter: in.Adapter, relay: in.Relay, modelName: strings.Join(slices.Compact(video), ","),
				threshold: cfg.Confidence,
			}
		}
	}
	r.reconcile(ctx, wanted, out, false)
}

func (r *Registry) reconcile(ctx context.Context, wanted map[jobKey]jobSpec, out chan<- model.Event, plugins bool) {
	if r.safety == nil || r.safety.Snapshot().SafetyStopped {
		r.stopIf(func(jobKey, *job) bool { return true })
		return
	}
	// 新旧配置只决定检测范围，同一订阅已覆盖的项目均可释放解码器。
	r.mu.Lock()
	for k, spec := range wanted {
		nativeKey := jobKey{kind: deviceEvents, id: k.id}
		sub, ok := wanted[nativeKey]
		old := r.jobs[nativeKey]
		if k.kind != localAnalysis || !ok || old == nil || old.parent != ctx.Done() || old.out != out ||
			!reflect.ValueOf(sub).Comparable() || sub != old.spec {
			continue
		}
		spec.modelName = uncovered(spec.modelName, old)
		if spec.modelName == "" {
			delete(wanted, k)
		} else {
			wanted[k] = spec
		}
	}
	r.mu.Unlock()
	r.stopIf(func(k jobKey, old *job) bool {
		if (k.kind == plugin) != plugins {
			return false
		}
		spec, ok := wanted[k]
		// 非可比的自定义适配器无法确认同一性，保守重建。
		if ok && old.ctx.Err() == nil && old.parent == ctx.Done() && old.out == out &&
			reflect.ValueOf(spec).Comparable() && spec == old.spec {
			delete(wanted, k)
			return false
		}
		return true
	})
	if ctx.Err() != nil || out == nil || r.safety.Snapshot().SafetyStopped {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, spec := range wanted {
		if k.kind == localAnalysis {
			native := r.jobs[jobKey{kind: deviceEvents, id: k.id}]
			spec.modelName = uncovered(spec.modelName, native)
			if spec.modelName == "" {
				continue
			}
		}
		child, cancel := context.WithCancel(ctx)
		j := &job{spec: spec, parent: ctx.Done(), out: out, ctx: child, cancel: cancel, done: make(chan struct{})}
		r.jobs[k] = j
		go r.run(k, j)
	}
}

// 调用方持有 r.mu。
func uncovered(names string, native *job) string {
	if native == nil || native.ctx.Err() != nil || len(native.observed) == 0 {
		return names
	}
	var remaining []string
	for _, name := range strings.Split(names, ",") {
		if !native.observed[model.AlgorithmEvent(name)] {
			remaining = append(remaining, name)
		}
	}
	return strings.Join(remaining, ",")
}

// 同时向全部陈旧任务发出停止信号，然后等待 ffmpeg、注册请求与转发协程退出。
// 等待期间不持有 mu，其他任务和状态查询不受影响。
func (r *Registry) stopIf(remove func(jobKey, *job) bool) {
	var stopped []<-chan struct{}
	r.mu.Lock()
	for k, j := range r.jobs {
		if remove(k, j) {
			j.cancel()
			stopped = append(stopped, j.done)
		}
	}
	r.mu.Unlock()
	for _, done := range stopped {
		<-done
	}
}

func (r *Registry) Scheduled() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	active := 0
	for _, j := range r.jobs {
		if j.ctx.Err() == nil {
			active++
		}
	}
	return active
}

func (r *Registry) run(key jobKey, j *job) {
	defer func() {
		j.cancel()
		r.mu.Lock()
		delete(r.jobs, key)
		r.mu.Unlock()
		close(j.done)
	}()
	for j.ctx.Err() == nil && !r.safety.Snapshot().SafetyStopped {
		// 断流时释放本轮产生的全部资源，避免重连期间保留上次会话。
		attempt, cancel := context.WithCancel(j.ctx)
		err := r.start(attempt, key, j)
		cancel()
		if errors.Is(err, model.ErrUnsupported) {
			return
		}
		select {
		case <-j.ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (r *Registry) start(ctx context.Context, key jobKey, j *job) error {
	spec := j.spec
	switch {
	case spec.events != nil:
		events, err := spec.events.Events(ctx)
		if err != nil {
			return err
		}
		var observe func(model.EventType, map[string]any)
		if key.kind == deviceEvents {
			observe = func(kind model.EventType, data map[string]any) {
				r.confirmNative(key, j, kind, data)
			}
		}
		forwardEvents(ctx, events, key.id, spec.device.Protocol, j.out, observe)
		r.mu.Lock()
		r.invalidateLocked(j)
		r.mu.Unlock()
	case key.kind == localAnalysis:
		runAnalysis(ctx, spec.adapter, spec.relay, key.id, model.AlgorithmConfig{Model: spec.modelName, Confidence: spec.threshold}, j.out, func(name string) {
			r.mu.Lock()
			if j.samples == nil {
				j.samples = make(map[string]time.Time)
			}
			j.samples[name] = time.Now()
			r.mu.Unlock()
		})
		r.mu.Lock()
		j.samples = nil
		r.mu.Unlock()
	case key.kind == plugin:
		events := make(chan model.Event, 16)
		if err := spec.detector.Start(ctx, &spec.device, events); err != nil {
			return err
		}
		forwardEvents(ctx, events, key.id, spec.device.Protocol, j.out, nil)
	}
	return nil
}

func (r *Registry) confirmNative(key jobKey, src *job, kind model.EventType, data map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if src.ctx.Err() != nil || r.jobs[key] != src || !r.checkEpochLocked(src) || src.observed[kind] {
		return
	}
	// 排队中的旧告警仍需转发，但不能据此暂停新订阅下的本地补充。
	if epoch, tagged := data["subscription_epoch"]; tagged && epoch != src.epoch {
		return
	}
	if src.observed == nil {
		src.observed = make(map[model.EventType]bool)
	}
	src.observed[kind] = true
	for k, j := range r.jobs {
		if k.kind != localAnalysis || k.id != key.id {
			continue
		}
		if remaining := uncovered(j.spec.modelName, src); remaining != j.spec.modelName {
			j.cancel()
			if remaining != "" {
				r.coverageChanged = true
			}
		}
	}
}

func (r *Registry) invalidateLocked(j *job) {
	if len(j.observed) != 0 {
		j.observed = nil
		r.coverageChanged = true
	}
}

func (r *Registry) checkEpochLocked(j *job) bool {
	if provider, ok := j.spec.events.(interface{ EventEpoch() uint64 }); ok {
		if epoch := provider.EventEpoch(); epoch != j.epoch {
			r.invalidateLocked(j)
			j.epoch = epoch
		}
	}
	// XM 断开后仍可能有排队事件，不能等通道排空才恢复已选补充。
	if provider, ok := j.spec.events.(interface{ EventStatus() string }); ok && provider.EventStatus() != "subscribed" {
		r.invalidateLocked(j)
		return false
	}
	return true
}

// RefreshCoverage 仅在实际断开或更换订阅时撤销证据。长时间没有人经过不算断线。
func (r *Registry) RefreshCoverage() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expireGBMotionLocked()
	for k, j := range r.jobs {
		if k.kind == deviceEvents && len(j.observed) != 0 {
			r.checkEpochLocked(j)
		}
	}
	changed := r.coverageChanged
	r.coverageChanged = false
	return changed
}

// NativeEpochs 只读适配器的当前订阅代次。数值只在同一适配器及通道生命周期内可比。
func (r *Registry) NativeEpochs() map[string]uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	epochs := make(map[string]uint64)
	for key, j := range r.jobs {
		if key.kind != deviceEvents || j.ctx.Err() != nil {
			continue
		}
		if provider, ok := j.spec.events.(interface{ EventEpoch() uint64 }); ok {
			epochs[key.id] = provider.EventEpoch()
		}
	}
	return epochs
}

// Coverage 分开报告本次订阅实际收到的类型、本地已调度的模型。
// 已调度不说明取流、解码或推理一定成功。
func (r *Registry) Coverage() (map[string][]model.EventType, map[string][]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	observed := make(map[string][]model.EventType)
	r.expireGBMotionLocked()
	for id := range r.gbMotion {
		observed[id] = []model.EventType{model.EventMotion}
	}
	local := make(map[string][]string)
	for k, j := range r.jobs {
		if j.ctx.Err() != nil {
			continue
		}
		switch k.kind {
		case deviceEvents:
			// 状态页可能早于定时巡检看到断线。撤销旧证据，但保留重新调度信号。
			if len(j.observed) != 0 {
				r.checkEpochLocked(j)
			}
			for kind := range j.observed {
				observed[k.id] = append(observed[k.id], kind)
			}
			slices.Sort(observed[k.id])
		case localAnalysis:
			local[k.id] = append(local[k.id], strings.Split(j.spec.modelName, ",")...)
		}
	}
	for _, names := range local {
		slices.Sort(names)
	}
	return observed, local
}

// Running reports only current jobs that actually processed a recent sample,
// including negative detections. A registered task alone is not evidence.
func (r *Registry) Running() map[string][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string][]string)
	for k, j := range r.jobs {
		if k.kind != localAnalysis || j.ctx.Err() != nil {
			continue
		}
		for name, stamp := range j.samples {
			if time.Since(stamp) < analysisFrameTimeout {
				out[k.id] = append(out[k.id], name)
			}
		}
	}
	return out
}
