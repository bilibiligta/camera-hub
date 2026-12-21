package api

// 小米云台 PTZ 代理。
//
// 设计约束（与 control 层一致，SEC-ACT-01 / SEC-ACT-02 / SEC-WAF-01）：
//  1. 执行器只在人工管理员会话下动作：入口必须经 authRequired + requireAdmin，
//     并在代理内部再次调用 control.RequireHumanSession 做纵深校验；
//     自动化规则、算法事件、定时任务拿不到 HumanSession，无法驱动本接口。
//  2. 单次动作时长硬上限与冷却沿用 SafetyConfig，不接受无限/持续转动。
//  3. 一键安全停（SafetyState.PTZEnabled()==false）会在每一步前复查并立即中止。
//  4. 出站 HTTP 复用 control.NewEgressHTTPClient 构造的严格白名单客户端，禁止绕过。
//
// fork 实现的调研结论（bcamarneiro/go2rtc @93d516d）：
//  POST /api/xiaomi/motor?src=<stream>&operation=<1-4>&hold=<秒>
//  operation 仅接受 1(左)/2(右)/3(上)/4(下)，**没有 operation=0 停止命令**；
//  云台动作是"单次步进"（等同米家 App 点按），不是连续转动。hold 表示临时流在
//  最后一步之后保留的秒数（默认 10s，0 为立即释放）。因此"停车"语义为：
//  停止继续下发步进指令 + 最后一步用 hold=0 立即释放临时流，无需额外 stop 命令。

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

const (
	// xiaomiMotorStepInterval 是模拟"按住方向键"的步进间隔。
	// 每次 HTTP 请求对应一次物理步进，间隔过密会压垮 cs2 会话，过疏则不连贯。
	xiaomiMotorStepInterval = 150 * time.Millisecond
	// xiaomiMotorHoldSeconds 是中间步骤保留临时流的秒数，保证连续步进不重复拨号。
	// 最后一步会改用 hold=0 立即释放，实现"停车"。
	xiaomiMotorHoldSeconds = 2
	// xiaomiMotorStepTimeout 是单次步进 HTTP 调用的超时，短于全局 10s 以便安全停快速生效。
	xiaomiMotorStepTimeout = 3 * time.Second
)

// XiaomiPTZProxy 把平台侧云台指令翻译成 go2rtc fork 的 motor API。
// 它不持有任何小米账号凭据；账号/令牌仍在 go2rtc 本地配置中，平台只传设备流名。
type XiaomiPTZProxy struct {
	go2rtc      *protocol.Go2RTCClient
	control     *control.ControlLock
	lookup      func(string) protocol.Adapter
	safety      *control.SafetyState
	maxDuration time.Duration
	cooldown    time.Duration

	mu      sync.Mutex
	owner   string                        // 当前持有云台控制权的会话 ID
	lastAt  time.Time                     // 上一次动作时间，用于冷却
	cancels map[string]context.CancelFunc // 每设备进行中的步进循环取消函数
}

// NewXiaomiPTZProxy 构造小米云台代理。
// go2rtc 的 HTTP 客户端必须是 control.NewEgressHTTPClient 构造的白名单客户端。
func NewXiaomiPTZProxy(go2rtc *protocol.Go2RTCClient, safety *control.SafetyState, cfg model.SafetyConfig) *XiaomiPTZProxy {
	return &XiaomiPTZProxy{
		go2rtc:      go2rtc,
		control:     &control.ControlLock{},
		safety:      safety,
		maxDuration: cfg.PTZMaxDuration(),
		cooldown:    cfg.PTZCooldown(),
		cancels:     make(map[string]context.CancelFunc),
	}
}

// xiaomiOperation 把平台方向映射为 fork 的 operation 编码。
// 仅左/右/上/下四种；变焦(in/out)与 stop 不属于小米 motor API 能力。
func xiaomiOperation(direction model.PTZDirection) (int, bool) {
	switch direction {
	case model.PTZLeft:
		return 1, true
	case model.PTZRight:
		return 2, true
	case model.PTZUp:
		return 3, true
	case model.PTZDown:
		return 4, true
	default:
		return 0, false
	}
}

// Move 执行一次小米云台动作：在 duration 内按固定间隔连续下发步进，最后一步释放临时流。
// 执行器只在人工会话下动作：没有 HumanSession 或非管理员一律拒绝。
func (p *XiaomiPTZProxy) Move(ctx context.Context, deviceID string, direction model.PTZDirection, durationMS int) error {
	// 纵深校验：即使上层路由漏掉鉴权，这里也拿不到自动化/算法路径的会话。
	session, err := control.RequireHumanSession(ctx)
	if err != nil {
		return err
	}
	if !p.safety.PTZEnabled() {
		return model.ErrDisabled
	}
	operation, ok := xiaomiOperation(direction)
	if !ok {
		return model.ErrUnsupported
	}
	if strings.TrimSpace(deviceID) == "" {
		return model.ErrNotFound
	}

	if !p.control.TryAcquire() {
		return model.ErrConflict
	}
	defer p.control.Release()
	now := time.Now()
	p.mu.Lock()
	// 已有其他会话正在控制时直接拒绝，避免多源抖动（与 PTZController 一致）。
	if p.owner != "" && p.owner != session.SessionID {
		p.mu.Unlock()
		return model.ErrConflict
	}
	if !p.lastAt.IsZero() && now.Sub(p.lastAt) < p.cooldown {
		p.mu.Unlock()
		return model.ErrRateLimited
	}
	// 同一设备若上一次循环尚未结束，先取消它，保证同一时刻只有一个方向序列。
	if cancel := p.cancels[deviceID]; cancel != nil {
		cancel()
	}
	p.mu.Unlock()

	duration := time.Duration(durationMS) * time.Millisecond
	if duration <= 0 {
		duration = p.maxDuration
	}
	if duration > p.maxDuration {
		duration = p.maxDuration
	}

	// 从人工会话上下文派生可取消上下文，取消时 HumanSession 仍然保留。
	runCtx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	p.mu.Lock()
	if p.lookup != nil {
		adapter := p.lookup(deviceID)
		if adapter == nil || adapter.Device().Protocol != model.ProtocolXiaomi || !adapter.Device().Capabilities.PTZ {
			p.mu.Unlock()
			return model.ErrUnsupported
		}
	}
	p.owner = session.SessionID
	p.cancels[deviceID] = cancel
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.cancels, deviceID)
		if p.owner == session.SessionID {
			p.owner = ""
		}
		p.lastAt = time.Now()
		p.mu.Unlock()
	}()

	steps := int(duration / xiaomiMotorStepInterval)
	if steps < 1 {
		steps = 1
	}
	for i := 0; i < steps; i++ {
		// 人工停止 / 一键安全停会在下一步前生效。
		select {
		case <-runCtx.Done():
			return nil
		default:
		}
		if !p.safety.PTZEnabled() {
			return model.ErrDisabled
		}

		// 最后一步用 hold=0 立即释放临时流 —— 这就是本 fork 的"停车"方式。
		hold := xiaomiMotorHoldSeconds
		if i == steps-1 {
			hold = 0
		}
		if err := p.step(runCtx, deviceID, operation, hold); err != nil {
			if runCtx.Err() == context.Canceled {
				return nil
			}
			return err
		}
		if i < steps-1 {
			select {
			case <-runCtx.Done():
				return nil
			case <-time.After(xiaomiMotorStepInterval):
			}
		}
	}
	return nil
}

// Stop 由人工会话显式停止指定设备正在进行的步进循环。
// fork 没有 operation=0；停止 = 不再下发步进，由最后一步的 hold=0 释放临时流。
func (p *XiaomiPTZProxy) Stop(ctx context.Context, deviceID string) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	p.cancelDevice(deviceID)
	return nil
}

func (p *XiaomiPTZProxy) cancelDevice(deviceID string) {
	p.mu.Lock()
	cancel := p.cancels[deviceID]
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *XiaomiPTZProxy) cancelSession(owner string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.owner == owner {
		for _, cancel := range p.cancels {
			cancel()
		}
	}
}

// ForceStopAll 供一键安全停调用：无条件取消所有进行中的步进循环。
// 不要求会话（安全停是紧急动作），且每步前的安全状态复查也会兜底。
func (p *XiaomiPTZProxy) ForceStopAll() {
	p.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(p.cancels))
	for _, cancel := range p.cancels {
		cancels = append(cancels, cancel)
	}
	p.owner = ""
	p.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// step 下发一次步进请求。使用注入的白名单 HTTP 客户端，绝不自行构造 http.Client。
// 错误信息不包含 src（设备流名可能含账号信息），避免凭据进入日志。
func (p *XiaomiPTZProxy) step(ctx context.Context, deviceID string, operation, hold int) error {
	if p.go2rtc == nil || p.go2rtc.HTTP == nil || strings.TrimSpace(p.go2rtc.BaseURL) == "" {
		return fmt.Errorf("go2rtc API 未配置")
	}
	query := url.Values{}
	query.Set("src", deviceID)
	query.Set("operation", strconv.Itoa(operation))
	query.Set("hold", strconv.Itoa(hold))
	endpoint := strings.TrimRight(p.go2rtc.BaseURL, "/") + "/api/xiaomi/motor?" + query.Encode()

	stepCtx, cancel := context.WithTimeout(ctx, xiaomiMotorStepTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(stepCtx, http.MethodPost, endpoint, nil)
	if err != nil {
		return fmt.Errorf("构造小米云台请求失败: %w", err)
	}
	resp, err := p.go2rtc.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("调用小米云台接口失败: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("小米云台接口返回状态码 %d", resp.StatusCode)
	}
	return nil
}

// IsXiaomiDevice 判断设备是否为小米协议，防止把 motor 指令误发给其他协议设备。
func (h *Hub) IsXiaomiDevice(id string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	cfg, ok := h.configs[id]
	return ok && cfg.Protocol == model.ProtocolXiaomi
}

// handleXiaomiPTZ 提供 POST /api/v1/xiaomi/ptz。
// 请求体中的 source 字段一律忽略：执行器授权只来自鉴权后的人工会话，绝不信任客户端自称的来源。
func (s *Server) handleXiaomiPTZ(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	var body struct {
		DeviceID   string             `json:"device_id"`
		Direction  model.PTZDirection `json:"direction"`
		DurationMS int                `json:"duration_ms"`
		Duration   int                `json:"duration"`
		Source     string             `json:"source"`
	}
	if err := decodeJSON(r, &body); err != nil {
		handleError(w, err)
		return
	}
	_ = body.Source // 忽略客户端自称的来源，授权只来自人工会话
	if strings.TrimSpace(body.DeviceID) == "" {
		handleError(w, model.ErrNotFound)
		return
	}
	if !s.hub.IsXiaomiDevice(body.DeviceID) {
		handleError(w, model.ErrUnsupported)
		return
	}
	if s.xiaomiPTZ == nil {
		writeError(w, http.StatusServiceUnavailable, fmt.Errorf("小米云台代理未初始化"))
		return
	}

	// direction=stop 只取消进行中的循环，不产生新的物理动作。
	if body.Direction == model.PTZStop {
		if err := s.xiaomiPTZ.Stop(r.Context(), body.DeviceID); err != nil {
			handleError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
		return
	}
	duration := body.DurationMS
	if duration <= 0 {
		duration = body.Duration
	}
	if err := s.xiaomiPTZ.Move(r.Context(), body.DeviceID, body.Direction, duration); err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
