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

	mu        sync.Mutex
	detectors map[string]Detector
	enabled   bool
}

// NewRegistry 构造算法注册表。默认 enabled=false。
func NewRegistry(safety *control.SafetyState) *Registry {
	return &Registry{
		safety:    safety,
		detectors: make(map[string]Detector),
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
	r.mu.Lock()
	defer r.mu.Unlock()
	r.enabled = enabled
	return nil
}

// Enabled 返回算法是否启用。
func (r *Registry) Enabled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.enabled
}

// SetEnabledInternal 在构造期从持久化配置恢复算法开关，仅供 Hub 初始化调用。
// 算法只产生提醒、不产生物理动作，且仍受自动化总开关与安全停约束，因此不要求人工会话。
func (r *Registry) SetEnabledInternal(enabled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.enabled = enabled
}

// StartAll 启动所有已注册适配器。
// 即使启用，算法也只产生提醒；自动化总开关与一键安全停仍可随时关闭。
func (r *Registry) StartAll(ctx context.Context, devices []*model.Device, out chan<- model.Event) error {
	r.mu.Lock()
	enabled := r.enabled
	detectors := make([]Detector, 0, len(r.detectors))
	for _, detector := range r.detectors {
		detectors = append(detectors, detector)
	}
	r.mu.Unlock()
	if !enabled || !r.safety.AutomationEnabled() {
		return nil
	}
	for _, device := range devices {
		if device == nil || !device.Enabled || !device.Capabilities.Events {
			continue
		}
		for _, detector := range detectors {
			if err := detector.Start(ctx, device, out); err != nil {
				// 单个适配器失败不影响其他适配器，也不影响执行器安全默认态。
				continue
			}
		}
	}
	return nil
}

// CloseAll 关闭所有适配器。
func (r *Registry) CloseAll() {
	r.mu.Lock()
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
