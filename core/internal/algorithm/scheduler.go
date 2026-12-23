package algorithm

import (
	"context"
	"errors"
	"os"
	"reflect"
	"regexp"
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
	events   EventSource
	adapter  Source
	relay    Relay
	cfg      model.AlgorithmConfig
	detector Detector
	device   model.Device
}

type job struct {
	spec   jobSpec
	parent <-chan struct{}
	out    chan<- model.Event
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// Sync 按设备差异调度。设备原生告警独立于本地检测开关，二者都受自动化总开关约束。
// Hub 在自动化开关、设备和算法设置变化后调用；返回时被移除任务已退出。
func (r *Registry) Sync(ctx context.Context, inputs map[string]Input, cfg model.AlgorithmConfig, out chan<- model.Event) {
	r.update.Lock()
	defer r.update.Unlock()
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
		for _, modelName := range model.AlgorithmModels(cfg) {
			selected := strings.Contains(","+cfg.Devices+",", ","+id+",")
			if cfg.Devices == "" {
				selected = modelName != "local-cry"
			}
			eligible := modelName == "local-motion" ||
				((modelName == "local-sound" || modelName == "local-cry") && d.Capabilities.Audio)
			if modelName == "local-cry" && os.Getenv("CAMERA_HUB_CRY_SOCKET") == "" {
				eligible = false
			}
			if local && selected && !strings.Contains(","+cfg.Paused+",", ","+id+",") && in.Relay != nil && eligible {
				spec := cfg
				spec.Model = modelName
				wanted[jobKey{kind: localAnalysis, id: id, name: modelName}] = jobSpec{adapter: in.Adapter, relay: in.Relay, cfg: spec}
			}
		}
	}
	r.reconcile(ctx, wanted, out, false)
}

func (r *Registry) reconcile(ctx context.Context, wanted map[jobKey]jobSpec, out chan<- model.Event, plugins bool) {
	if r.safety == nil || !r.safety.AutomationEnabled() {
		r.stopIf(func(jobKey, *job) bool { return true })
		return
	}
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
	if ctx.Err() != nil || out == nil || !r.safety.AutomationEnabled() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, spec := range wanted {
		child, cancel := context.WithCancel(ctx)
		j := &job{spec: spec, parent: ctx.Done(), out: out, ctx: child, cancel: cancel, done: make(chan struct{})}
		r.jobs[k] = j
		go r.run(k, j)
	}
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
	for j.ctx.Err() == nil && r.safety.AutomationEnabled() {
		// 断流时释放本轮产生的全部资源，避免重连期间保留上次会话。
		attempt, cancel := context.WithCancel(j.ctx)
		err := j.start(attempt, key)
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

func (j *job) start(ctx context.Context, key jobKey) error {
	spec := j.spec
	switch {
	case spec.events != nil:
		events, err := spec.events.Events(ctx)
		if err != nil {
			return err
		}
		forwardEvents(ctx, events, key.id, spec.device.Protocol, j.out)
	case key.kind == localAnalysis:
		runAnalysis(ctx, spec.adapter, spec.relay, key.id, spec.cfg, j.out)
	case key.kind == plugin:
		events := make(chan model.Event, 16)
		if err := spec.detector.Start(ctx, &spec.device, events); err != nil {
			return err
		}
		forwardEvents(ctx, events, key.id, spec.device.Protocol, j.out)
	}
	return nil
}
