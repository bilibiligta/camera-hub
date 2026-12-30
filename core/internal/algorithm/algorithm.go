// Package algorithm 提供算法适配器接口与事件路由。
// 结构性安全约束：本包只输出 model.Event 与 Reminder，不持有任何执行器引用；
// 因此算法路径在代码层面无法调用云台/对讲（SEC-BABY-01 / ACT-05）。
package algorithm

import (
	"context"
	"fmt"
	"sync"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
)

// Detector 是算法适配器统一接口。
// Start 只往 out 通道写事件；无任何 PTZ/Talk 方法。
type Detector interface {
	Name() string
	Start(ctx context.Context, device *model.Device, out chan<- model.Event) error
	Close() error
}

// BabyCryPlugin 是婴儿哭声检测插件接口。
// 插件即使输出 baby_cry 事件，也只能经 EventRouter 变成提醒，不能驱动执行器。
type BabyCryPlugin interface {
	Detector
	// ReminderText 必须包含"请人工查看确认"，不得使用"安全/正常"等确定性措辞。
	ReminderText() string
}

// Registry 管理已注册的算法适配器。默认关闭，需人工管理员会话启用。
type Registry struct {
	safety *control.SafetyState

	// 控制路径串行更新。取消任务后等待退出时不占用 mu。
	update          sync.Mutex
	mu              sync.Mutex
	detectors       map[string]Detector
	enabled         bool
	jobs            map[jobKey]*job
	gbMotion        map[string]gbMotionProof
	coverageChanged bool
}

// NewRegistry 构造算法注册表。默认 enabled=false。
func NewRegistry(safety *control.SafetyState) *Registry {
	return &Registry{
		safety:    safety,
		detectors: make(map[string]Detector),
		jobs:      make(map[jobKey]*job),
	}
}

// Register 注册一个算法适配器。
func (r *Registry) Register(detector Detector) error {
	if detector == nil {
		return fmt.Errorf("算法适配器为空")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.detectors[detector.Name()] = detector
	return nil
}

// RegisterBabyCryPlugin 注册婴儿哭声插件；未注册时该能力不存在。
func (r *Registry) RegisterBabyCryPlugin(plugin BabyCryPlugin) error {
	if plugin == nil {
		return fmt.Errorf("婴儿哭声插件为空")
	}
	return r.Register(plugin)
}

// SetEnabled 由人工管理员会话启用/停用算法。
func (r *Registry) SetEnabled(ctx context.Context, enabled bool) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	r.SetEnabledInternal(enabled)
	return nil
}

// Enabled 返回算法是否启用。
func (r *Registry) Enabled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.enabled
}

// SetEnabledInternal 供 Hub 恢复持久化设置。关闭本地检测不影响设备原生告警。
func (r *Registry) SetEnabledInternal(enabled bool) {
	r.update.Lock()
	defer r.update.Unlock()
	r.mu.Lock()
	r.enabled = enabled
	r.mu.Unlock()
	if !enabled {
		r.stopIf(func(k jobKey, _ *job) bool { return k.kind != deviceEvents })
	}
}

// StartAll 将注册插件纳入同一生命周期，重复调用不会为同一设备重复订阅。
func (r *Registry) StartAll(ctx context.Context, devices []*model.Device, out chan<- model.Event) error {
	r.update.Lock()
	defer r.update.Unlock()
	wanted := make(map[jobKey]jobSpec)
	r.mu.Lock()
	if r.enabled {
		for _, d := range devices {
			if d == nil || !d.Enabled || !d.Capabilities.Events || !deviceIDPattern.MatchString(d.ID) {
				continue
			}
			for name, detector := range r.detectors {
				key := jobKey{kind: plugin, id: d.ID, name: name}
				if target, ok := detector.(*ONVIFEventDetector); ok {
					// 直接读取源通道，断开时与 Hub 订阅使用相同的重连机制。
					if target.id == d.ID && target.source != nil {
						wanted[key] = jobSpec{events: target.source, device: model.Device{Protocol: model.ProtocolONVIF}}
					}
					continue
				}
				// 插件不接收流地址、设备名称或上次错误。
				device := model.Device{ID: d.ID, Protocol: d.Protocol, Enabled: true, Capabilities: d.Capabilities}
				wanted[key] = jobSpec{detector: detector, device: device}
			}
		}
	}
	r.mu.Unlock()
	r.reconcile(ctx, wanted, out, true)
	return nil
}

// CloseAll 同步结束所有任务，退出后才允许关闭或替换旧适配器。
func (r *Registry) CloseAll() {
	r.update.Lock()
	defer r.update.Unlock()
	r.stopIf(func(jobKey, *job) bool { return true })
	r.mu.Lock()
	r.gbMotion = nil
	detectors := make([]Detector, 0, len(r.detectors))
	for _, detector := range r.detectors {
		detectors = append(detectors, detector)
	}
	r.mu.Unlock()
	for _, detector := range detectors {
		_ = detector.Close()
	}
}

// BabyCrySlot 是婴儿哭声检测插件的加载位。
// 首版不加载任何具体模型（默认关闭）；如需接入，注册实现 BabyCryPlugin 的适配器即可。
type BabyCrySlot struct{}

// Name 返回适配器名称。
func (s *BabyCrySlot) Name() string { return "baby_cry_slot" }

// Start 在未加载模型时不产生任何事件。
func (s *BabyCrySlot) Start(ctx context.Context, device *model.Device, out chan<- model.Event) error {
	return model.ErrUnsupported // 未加载具体模型，默认关闭
}

// Close 无需释放资源。
func (s *BabyCrySlot) Close() error { return nil }

// LoadPlugins 是插件加载位：仅扫描目录中的插件描述，不自动加载二进制、不自动启用。
// 当前版本返回空列表并明确提示未加载模型，避免引入未经验证的第三方代码。
func (r *Registry) LoadPlugins(ctx context.Context, dir string) ([]string, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	return []string{}, fmt.Errorf("插件加载位：当前版本未加载任何婴儿哭声模型，默认关闭")
}

// CooldownWindow 返回提醒限流窗口，避免高频事件造成通知轰炸。
func CooldownWindow() time.Duration { return 30 * time.Second }
