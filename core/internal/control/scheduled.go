package control

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

var (
	ErrScheduledOpen   = errors.New("广播音频通道未建立")
	ErrScheduledClosed = errors.New("广播音频通道已中断")
)

// 本文件落实 v1.7.32「服务端定时广播执行器」所需的进程内特权入口。
//
// 安全边界（与项目既有规则一致，且不得放宽）：
//  1. 这里不签发令牌、不读取请求头、不改变任何 HTTP 鉴权；调用者只能是 api 包的定时执行器，
//     因此不会为事件、算法或外部请求开辟新的执行器通道。
//  2. 对讲开关仍由 SafetyState.TalkEnabled() 统一把守：一键安全停锁存后，开始与每一帧都会被拒绝。
//  3. 与云台、人工对讲共用同一把 ControlLock：设备被人工会话占用时拿不到锁，直接放弃该设备。
//  4. 不记录设备凭据与流地址；错误只使用包内既有哨兵错误，便于上层收敛成中文原因。
//
// 与 talk.go 的关系：本文件只新增方法，复用同包的 talkState、ControlLock 与 endTalk，
// 不修改人工对讲的既有逻辑与语义。

const (
	// ScheduledTalkOpenTimeout 是打开设备对讲链路的上限，与人工对讲保持同一量级。
	ScheduledTalkOpenTimeout = 10 * time.Second

	// scheduledTalkFrameBytes 是单帧 A-law 字节数（20 毫秒 @ 8 kHz）。
	scheduledTalkFrameBytes = 160
)

// ScheduledTalk 表示一次进程内定时广播持有的音频通道。
// 句柄只能由 StartScheduled 产生，调用方无法伪造；StopScheduled 必须成对调用以释放控制锁。
type ScheduledTalk struct {
	controller *TalkController
	deviceID   string
	owner      string
	state      *talkState
	task       context.Context
}

type scheduledBroadcastKey struct{}

// IsScheduledBroadcast 只认可已占用对应设备控制锁的国标广播。
// 不签发人工管理员身份。启动与写帧分开检查，任务取消或释放后旧上下文失效。
func IsScheduledBroadcast(ctx context.Context, channel string, opening bool) bool {
	t, _ := ctx.Value(scheduledBroadcastKey{}).(*ScheduledTalk)
	if t == nil || t.task.Err() != nil || ctx.Err() != nil || ctx.Value(model.TalkModeKey{}) != model.TalkBroadcast {
		return false
	}
	c := t.controller
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.active[t.deviceID]
	if st == nil || st != t.state || st.sessionID != t.owner || st.pending != opening || !c.safety.TalkEnabled() ||
		(!st.expiresAt.IsZero() && !time.Now().Before(st.expiresAt)) {
		return false
	}
	gb, ok := st.adapter.(*protocol.GB28181Adapter)
	return ok && gb.MatchesBroadcastChannel(channel)
}

// DeviceID 返回通道对应的设备标识，供上层写失败明细。
func (t *ScheduledTalk) DeviceID() string {
	if t == nil {
		return ""
	}
	return t.deviceID
}

// StartScheduled 为定时广播打开某设备的对讲通道。
//
// 返回 model.ErrConflict 表示设备正被人工会话占用（调用方应跳过该设备并记失败明细）；
// 返回 model.ErrDisabled 表示被安全态拒绝；返回 model.ErrNotFound/ErrUnsupported 表示设备不可用。
func (c *TalkController) StartScheduled(ctx context.Context, deviceID, owner string) (*ScheduledTalk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deviceID = strings.TrimSpace(deviceID)
	owner = strings.TrimSpace(owner)
	if deviceID == "" || owner == "" {
		return nil, fmt.Errorf("%w: 定时广播缺少设备或执行者标识", model.ErrUnsupported)
	}
	if !c.safety.TalkEnabled() {
		return nil, model.ErrDisabled
	}
	adapter := c.lookup(deviceID)
	if adapter == nil {
		return nil, model.ErrNotFound
	}
	if !adapter.Device().Capabilities.Talk {
		return nil, model.ErrUnsupported
	}
	if _, ok := adapter.(protocol.TalkAudioWriter); !ok {
		return nil, model.ErrUnsupported
	}

	// 与云台、人工对讲共享控制锁：被占用就立即放弃，绝不排队等待。
	if !c.control.acquireTalk(deviceID, owner, true) {
		return nil, fmt.Errorf("%w: 设备正被人工会话占用", model.ErrConflict)
	}
	// 抢锁期间可能发生一键安全停，必须重新确认后才建立链路。
	if !c.safety.TalkEnabled() {
		c.control.releaseTalk(deviceID, true)
		return nil, model.ErrDisabled
	}

	openCtx, cancel := context.WithTimeout(ctx, ScheduledTalkOpenTimeout)
	state := &talkState{adapter: adapter, sessionID: owner, pending: true, cancel: cancel, continuous: true}
	c.mu.Lock()
	enabled := c.safety.TalkEnabled()
	if !enabled || c.lookup(deviceID) != adapter {
		c.mu.Unlock()
		cancel()
		c.control.releaseTalk(deviceID, true)
		if !enabled {
			return nil, model.ErrDisabled
		}
		return nil, model.ErrNotFound
	}
	c.active[deviceID] = state
	c.mu.Unlock()

	mode := model.TalkAuto
	talk := &ScheduledTalk{controller: c, deviceID: deviceID, owner: owner, state: state, task: ctx}
	if adapter.Device().Protocol == model.ProtocolGB28181 {
		mode = model.TalkBroadcast
		openCtx = context.WithValue(openCtx, scheduledBroadcastKey{}, talk)
	}
	err := adapter.Talk(context.WithValue(openCtx, model.TalkModeKey{}, mode), true)
	conflict := errors.Is(err, model.ErrConflict)
	c.mu.Lock()
	if err == nil {
		err = openCtx.Err()
	}
	cancel()
	state.pending = false
	switch {
	case !c.safety.TalkEnabled():
		err = model.ErrDisabled
	case ctx.Err() != nil:
		err = ctx.Err()
	case errors.Is(err, model.ErrDisabled):
		err = ErrScheduledOpen
	}
	if err != nil {
		delete(c.active, deviceID)
		c.mu.Unlock()
		// 同一设备可能有重复别名。通道冲突时不能挂断先前占用者。
		if !conflict {
			endTalk(adapter)
		}
		c.control.releaseTalk(deviceID, true)
		return nil, err
	}
	c.armIdleTimer(deviceID, state)
	diagnostics.RecordAction(diagnostics.ActionBroadcastStart)
	c.mu.Unlock()
	return talk, nil
}

// WriteScheduled 写入一帧 A-law 音频。
// 与 WriteAudio 的差别只有一点：不要求人工会话（调用方是进程内执行器），
// 其余校验（帧长度、安全态、通道归属、待定状态）保持一致。
func (c *TalkController) WriteScheduled(ctx context.Context, talk *ScheduledTalk, alaw []byte) error {
	if talk == nil || talk.controller != c {
		return model.ErrUnsupported
	}
	if len(alaw) == 0 || len(alaw) > 1600 || len(alaw)%scheduledTalkFrameBytes != 0 {
		return model.ErrUnsupported
	}
	st := talk.state
	st.writeMu.Lock()
	defer st.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := talk.task.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	if !c.safety.TalkEnabled() {
		c.mu.Unlock()
		return model.ErrDisabled
	}
	if c.active[talk.deviceID] != st || st.sessionID != talk.owner || st.pending ||
		(!st.expiresAt.IsZero() && time.Now().After(st.expiresAt)) {
		c.mu.Unlock()
		return ErrScheduledClosed
	}
	sink, ok := st.adapter.(protocol.TalkAudioWriter)
	c.mu.Unlock()
	if !ok {
		return model.ErrUnsupported
	}
	if st.adapter.Device().Protocol == model.ProtocolGB28181 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		ctx = context.WithValue(ctx, model.TalkModeKey{}, model.TalkBroadcast)
		ctx = context.WithValue(ctx, scheduledBroadcastKey{}, talk)
	}
	if err := c.writeFrame(ctx, talk.deviceID, st, sink, alaw); err != nil {
		if !c.safety.TalkEnabled() {
			return model.ErrDisabled
		}
		if errors.Is(err, model.ErrDisabled) || errors.Is(err, model.ErrConflict) {
			return ErrScheduledClosed
		}
		return err
	}
	// 只有同一通道仍在生效时才续期空闲看门狗，避免为已释放的通道续命。
	c.mu.Lock()
	if c.active[talk.deviceID] == st {
		c.armIdleTimer(talk.deviceID, st)
	}
	c.mu.Unlock()
	return nil
}

// StopScheduled 结束定时广播通道：断开设备音频链路并释放控制锁。
// 与人工对讲的 Stop 一样，重复调用是幂等的（句柄不匹配时什么也不做）。
func (c *TalkController) StopScheduled(talk *ScheduledTalk) {
	if talk == nil || talk.controller != c {
		return
	}
	c.stopInternal(talk.deviceID, talk.state)
}
