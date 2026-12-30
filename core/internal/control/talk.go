package control

import (
	"context"
	"errors"
	"sync"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// 本文件落实：SEC-ACT-01（人工实时会话）、SEC-ACT-02（冷启动停用）、
// ACT-06/ACT-08（push-to-talk 超时自动结束并显式释放音频链路）、
// ACT-04（与云台共享控制锁）、SEC-WAF-01（一键安全停强制结束）。

// TalkStatus 是对讲状态，供 Web UI 显示"对讲中/已结束"。
type TalkStatus struct {
	Active    bool      `json:"active"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

type talkState struct {
	writeMu      sync.Mutex
	adapter      protocol.Adapter
	pending      bool
	cancel       context.CancelFunc // protected by c.mu, cancels opening or the in-flight frame
	sessionID    string
	expiresAt    time.Time
	timer        *time.Timer
	continuous   bool
	reconnecting bool
	lastRecovery time.Time
	recoveries   int
}

// TalkController 是对讲的唯一入口。对讲可由管理员人工实时发起，安全停用时阻断。
type TalkController struct {
	lookup  func(string) protocol.Adapter
	safety  *SafetyState
	config  model.SafetyConfig
	control *ControlLock

	mu       sync.Mutex
	active   map[string]*talkState
	draining map[*talkState]chan struct{}
}

// NewTalkController 构造对讲控制器。
func NewTalkController(adapters map[string]protocol.Adapter, safety *SafetyState, config model.SafetyConfig, control *ControlLock) *TalkController {
	if control == nil {
		control = &ControlLock{}
	}
	return &TalkController{
		lookup:   func(id string) protocol.Adapter { return adapters[id] },
		safety:   safety,
		config:   config,
		control:  control,
		active:   make(map[string]*talkState),
		draining: make(map[*talkState]chan struct{}),
	}
}

// Start 发起一次 push-to-talk 会话。
// 会话超时后自动结束；结束时显式调用 adapter.Talk(false) 释放音频链路。
func (c *TalkController) Start(ctx context.Context, deviceID string) error {
	return c.start(ctx, deviceID, false)
}

// StartBroadcast holds a human-authorized talk link while broadcast audio keeps arriving.
// A five-second idle watchdog releases the device if the sender disappears.
func (c *TalkController) StartBroadcast(ctx context.Context, deviceID string) error {
	return c.start(ctx, deviceID, true)
}

func (c *TalkController) start(ctx context.Context, deviceID string, continuous bool) error {
	session, err := RequireHumanSession(ctx)
	if err != nil {
		return err
	}
	if !c.safety.TalkEnabled() {
		return model.ErrDisabled
	}
	adapter := c.lookup(deviceID)
	if adapter == nil {
		diagnostics.Record("talk", "error", "设备 "+deviceID+" 未找到对讲适配器")
		return model.ErrNotFound
	}
	if !adapter.Device().Capabilities.Talk {
		diagnostics.Record("talk", "error", "设备 "+deviceID+" 未声明对讲能力")
		return model.ErrUnsupported
	}

	// 与云台共享控制锁，杜绝多控制源并发冲突。
	if !c.control.acquireTalk(deviceID, session.SessionID, continuous) {
		return model.ErrConflict
	}
	var openCtx context.Context
	var cancel context.CancelFunc
	if maxDuration := c.config.TalkMaxDuration(); maxDuration > 0 {
		openCtx, cancel = context.WithTimeout(ctx, min(12*time.Second, maxDuration))
	} else {
		openCtx, cancel = context.WithTimeout(ctx, 12*time.Second)
	}
	state := &talkState{adapter: adapter, sessionID: session.SessionID, pending: true, cancel: cancel, continuous: continuous}
	c.mu.Lock()
	if !c.safety.TalkEnabled() || c.lookup(deviceID) != adapter {
		c.mu.Unlock()
		cancel()
		c.control.releaseTalk(deviceID, continuous)
		return model.ErrDisabled
	}
	c.active[deviceID] = state
	c.mu.Unlock()
	start := time.Now()
	err = adapter.Talk(openCtx, true)
	if err == nil {
		err = openCtx.Err()
	}
	stage := diagnostics.TalkOpen
	if continuous {
		stage = diagnostics.BroadcastOpen
	}
	diagnostics.RecordStage(stage, start, err)
	cancel()
	c.mu.Lock()
	state.pending = false
	if err != nil || !c.safety.TalkEnabled() || state.cancel == nil || ctx.Err() != nil {
		delete(c.active, deviceID)
		c.mu.Unlock()
		endTalk(adapter)
		c.control.releaseTalk(deviceID, continuous)
		if err != nil {
			diagnostics.Record("talk", "error", "设备 "+deviceID+" 对讲启动失败: "+err.Error())
			return err
		}
		return model.ErrDisabled
	}
	duration := c.config.TalkMaxDuration()
	if duration > 0 && !continuous {
		state.expiresAt = time.Now().Add(duration)
		state.timer = time.AfterFunc(duration, func() { c.stopInternal(deviceID, state) })
	} else {
		c.armIdleTimer(deviceID, state)
	}
	if continuous {
		diagnostics.RecordAction(diagnostics.ActionBroadcastStart)
	} else {
		diagnostics.RecordAction(diagnostics.ActionTalkStart)
	}
	c.mu.Unlock()
	return nil
}

// 松手请求丢失时也能释放设备。只有同一会话成功上传音频才续期。
func (c *TalkController) armIdleTimer(id string, st *talkState) {
	const idle = 5 * time.Second
	st.expiresAt = time.Now().Add(idle)
	if st.timer == nil {
		st.timer = time.AfterFunc(idle, func() { c.stopIfIdle(id, st, true) })
	} else {
		st.timer.Reset(idle)
	}
}

func (c *TalkController) SetLookup(f func(string) protocol.Adapter) { c.lookup = f }

func (c *TalkController) WriteAudio(ctx context.Context, id string, alaw []byte) error {
	session, err := RequireHumanSession(ctx)
	if err != nil {
		return err
	}
	if len(alaw) == 0 || len(alaw) > 1600 || len(alaw)%160 != 0 {
		return model.ErrUnsupported
	}
	c.mu.Lock()
	st := c.active[id]
	if st == nil || st.pending || (!st.expiresAt.IsZero() && time.Now().After(st.expiresAt)) || !c.safety.TalkEnabled() {
		c.mu.Unlock()
		return model.ErrDisabled
	}
	if session.SessionID != st.sessionID {
		c.mu.Unlock()
		return model.ErrUnauthorized
	}
	sink, ok := st.adapter.(protocol.TalkAudioWriter)
	c.mu.Unlock()
	if !ok {
		return model.ErrUnsupported
	}
	st.writeMu.Lock()
	defer st.writeMu.Unlock()
	c.mu.Lock()
	active := c.active[id] == st && !st.pending && c.safety.TalkEnabled() && (st.expiresAt.IsZero() || !time.Now().After(st.expiresAt))
	c.mu.Unlock()
	if !active {
		return model.ErrDisabled
	}
	err = c.writeFrame(ctx, id, st, sink, alaw)
	if err == nil && (st.continuous || c.config.TalkMaxDuration() == 0) {
		c.mu.Lock()
		if c.active[id] == st {
			c.armIdleTimer(id, st)
		}
		c.mu.Unlock()
	}
	return err
}

// writeFrame runs under the session's write lock. A Xiaomi relay can stop
// pulling while the authorized user or task is still sending. Only reconnect
// that same session, never a replacement, and never replay an earlier clip.
func (c *TalkController) writeFrame(ctx context.Context, id string, st *talkState, sink protocol.TalkAudioWriter, data []byte) error {
	// Stop must be able to interrupt a blocked first write as well as a reconnect.
	// Publish cancellation only while this session still owns the device.
	c.mu.Lock()
	if c.active[id] != st || !c.safety.TalkEnabled() {
		c.mu.Unlock()
		return model.ErrDisabled
	}
	ctx, stopWrite := context.WithCancel(ctx)
	st.cancel = stopWrite
	c.mu.Unlock()
	defer func() {
		stopWrite()
		c.mu.Lock()
		st.cancel = nil
		st.reconnecting = false
		c.mu.Unlock()
	}()
	err := sink.WriteTalkAudio(ctx, data)
	if err == nil || ctx.Err() != nil || st.adapter.Device().Protocol != model.ProtocolXiaomi ||
		(!errors.Is(err, model.ErrDisabled) && !errors.Is(err, protocol.ErrRelayInterrupted)) {
		return err
	}
	recoverer, ok := st.adapter.(interface{ ReconnectTalk(context.Context) error })
	if !ok {
		return err
	}
	c.mu.Lock()
	valid := func() bool {
		return c.active[id] == st && !st.pending && c.safety.TalkEnabled() &&
			(st.expiresAt.IsZero() || time.Now().Before(st.expiresAt)) && c.lookup(id) == st.adapter
	}
	if !valid() || st.recoveries >= 2 || time.Since(st.lastRecovery) < 15*time.Second {
		c.mu.Unlock()
		return err
	}
	deadline := time.Now().Add(4 * time.Second)
	if !st.expiresAt.IsZero() && st.expiresAt.Before(deadline) {
		deadline = st.expiresAt
	}
	open, cancel := context.WithDeadline(ctx, deadline)
	st.reconnecting = true
	st.recoveries++
	st.lastRecovery = time.Now()
	c.mu.Unlock()
	defer cancel()
	start := time.Now()
	reopenErr := recoverer.ReconnectTalk(open)
	c.mu.Lock()
	active := valid() && open.Err() == nil
	c.mu.Unlock()
	if reopenErr != nil || !active {
		if reopenErr == nil {
			reopenErr = context.Canceled
		}
		diagnostics.RecordStage(diagnostics.XiaomiReconnect, start, reopenErr)
		return err
	}
	err = sink.WriteTalkAudio(open, data)
	diagnostics.RecordStage(diagnostics.XiaomiReconnect, start, err)
	return err
}

func (c *TalkController) Stop(ctx context.Context, id string) error {
	session, err := RequireHumanSession(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	st := c.active[id]
	c.mu.Unlock()
	if st == nil {
		return nil
	}
	if session.SessionID != st.sessionID {
		return model.ErrConflict
	}
	c.stopInternal(id, st)
	return nil
}

func (c *TalkController) Status(id string) TalkStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st := c.active[id]; st != nil && !st.pending {
		return TalkStatus{Active: true, ExpiresAt: st.expiresAt}
	}
	return TalkStatus{}
}

func endTalk(adapter protocol.Adapter) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = adapter.Talk(ctx, false)
}

func (c *TalkController) stopInternal(id string, expected *talkState) {
	c.stopIfIdle(id, expected, false)
}

func (c *TalkController) stopIfIdle(id string, expected *talkState, idle bool) {
	c.mu.Lock()
	st := c.active[id]
	if st == nil || (expected != nil && st != expected) || (idle && time.Now().Before(st.expiresAt)) {
		c.mu.Unlock()
		return
	}
	closeDevice := c.detachLocked(id, st, false)
	c.mu.Unlock()
	if closeDevice {
		c.finishStop(id, st)
	}
}

// Called under c.mu. Only the caller that detaches the session may close it.
func (c *TalkController) detachLocked(id string, st *talkState, force bool) bool {
	// Normal release drains the final frame. Pending opens and recovery must
	// stop immediately so they cannot re-establish a released channel.
	if st.cancel != nil && (force || st.pending || st.reconnecting) {
		st.cancel()
		st.cancel = nil
	}
	if st.pending {
		return false
	}
	delete(c.active, id)
	c.draining[st] = make(chan struct{})
	if st.timer != nil {
		st.timer.Stop()
	}
	return true
}

func (c *TalkController) finishStop(id string, st *talkState) {
	st.writeMu.Lock()
	defer st.writeMu.Unlock()
	endTalk(st.adapter)
	if st.continuous {
		diagnostics.RecordAction(diagnostics.ActionBroadcastStop)
	} else {
		diagnostics.RecordAction(diagnostics.ActionTalkStop)
	}
	c.control.releaseTalk(id, st.continuous)
	c.mu.Lock()
	close(c.draining[st])
	delete(c.draining, st)
	c.mu.Unlock()
}

func (c *TalkController) CancelDevice(id string) { c.stopInternal(id, nil) }

func (c *TalkController) ForceStopAll() {
	c.mu.Lock()
	// A normal release may already be waiting for the last frame. Keep that
	// close owner, but interrupt its write and wait until it releases control.
	wait := make([]<-chan struct{}, 0, len(c.draining))
	for st, done := range c.draining {
		if st.cancel != nil {
			st.cancel()
		}
		wait = append(wait, done)
	}
	states := make(map[string]*talkState, len(c.active))
	for id, st := range c.active {
		if c.detachLocked(id, st, true) {
			states[id] = st
		}
	}
	c.mu.Unlock()
	for id, st := range states {
		c.finishStop(id, st)
	}
	for _, done := range wait {
		<-done
	}
}

// CancelSession 在登出时只结束该登录发起的对讲，包括仍在建立中的连接。
func (c *TalkController) CancelSession(owner string) {
	c.mu.Lock()
	states := make(map[string]*talkState)
	for id, st := range c.active {
		if st.sessionID == owner {
			states[id] = st
		}
	}
	c.mu.Unlock()
	for id, st := range states {
		c.stopInternal(id, st)
	}
}
