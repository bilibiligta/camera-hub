package control

import (
	"context"
	"sync"

	"camera-hub/internal/model"
)

// 本文件落实 SEC-ACT-02（冷启动默认安全态）、SEC-WAF-01（一键安全停）、
// SEC-WAF-03（自动化可一键禁用且不得绕过安全停）。

// SafetyState 是全局安全状态机。构造时所有执行器与录像均为关闭；
// 配置文件不提供"启动时自动启用执行器"的开关，重启后绝不自动产生物理动作。
type SafetyState struct {
	mu sync.RWMutex

	ptzEnabled        bool
	talkEnabled       bool
	audioEnabled      bool
	recordEnabled     bool
	automationEnabled bool

	// stopLatched 为一键安全停锁存位。置位后所有开关读取均返回关闭，
	// 只能由管理员显式 ResetToDefaults 清除。
	stopLatched bool
}

// SafetySnapshot 是给 Web UI 展示的安全状态快照，不含任何敏感真值。
type SafetySnapshot struct {
	PTZEnabled        bool `json:"ptz_enabled"`
	TalkEnabled       bool `json:"talk_enabled"`
	AudioEnabled      bool `json:"audio_enabled"`
	RecordEnabled     bool `json:"record_enabled"`
	AutomationEnabled bool `json:"automation_enabled"`
	SafetyStopped     bool `json:"safety_stopped"`
}

// NewSafetyState 返回冷启动默认安全态：云台停用、对讲停用、录像停用、自动化停用。
func NewSafetyState() *SafetyState {
	return &SafetyState{}
}

// PTZEnabled 返回云台是否允许动作。
func (s *SafetyState) PTZEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.stopLatched && s.ptzEnabled
}

// TalkEnabled 返回对讲是否允许发起。
func (s *SafetyState) TalkEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.stopLatched && s.talkEnabled
}

// AudioEnabled 返回声音采集是否允许开启。
func (s *SafetyState) AudioEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.stopLatched && s.audioEnabled
}

// SetAudio 由人工管理员会话显式启用/停用声音采集。
func (s *SafetyState) SetAudio(ctx context.Context, enabled bool) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopLatched {
		return model.ErrDisabled
	}
	s.audioEnabled = enabled
	return nil
}

// RecordEnabled 返回录像是否允许启动。
func (s *SafetyState) RecordEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.stopLatched && s.recordEnabled
}

// AutomationEnabled 返回自动化联动是否允许产生提醒（注意：自动化永不驱动执行器）。
func (s *SafetyState) AutomationEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.stopLatched && s.automationEnabled
}

// SetPTZ 由人工管理员会话显式启用/停用云台。
func (s *SafetyState) SetPTZ(ctx context.Context, enabled bool) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopLatched {
		return model.ErrDisabled
	}
	s.ptzEnabled = enabled
	return nil
}

// SetTalk 由人工管理员会话显式启用/停用对讲。
func (s *SafetyState) SetTalk(ctx context.Context, enabled bool) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopLatched {
		return model.ErrDisabled
	}
	s.talkEnabled = enabled
	return nil
}

// SetRecord 由人工管理员会话显式启用/停用录像。
func (s *SafetyState) SetRecord(ctx context.Context, enabled bool) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopLatched {
		return model.ErrDisabled
	}
	s.recordEnabled = enabled
	return nil
}

// SetAutomation 由人工管理员会话显式启用/停用自动化联动。
// 即使启用，自动化也仅能产生提醒，不能调用 PTZ/Talk（SEC-ACT-01）。
func (s *SafetyState) SetAutomation(ctx context.Context, enabled bool) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopLatched {
		return model.ErrDisabled
	}
	s.automationEnabled = enabled
	return nil
}

// StopAll 落实 SEC-WAF-01：一键安全停，禁用全部云台/对讲/录像/自动化并锁存。
// 本方法不接受 context，刻意不要求会话——任何人（含家人）在紧急情况下都能调用，
// 但 REST 层仍对调用者做鉴权；锁存后无法被自动化或缓存指令绕过。
func (s *SafetyState) StopAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLatched = true
	s.ptzEnabled = false
	s.talkEnabled = false
	s.audioEnabled = false
	s.recordEnabled = false
	s.automationEnabled = false
}

// ResetToDefaults 由人工管理员会话清除安全停锁存，回到冷启动默认安全态。
func (s *SafetyState) ResetToDefaults(ctx context.Context) error {
	if _, err := RequireHumanSession(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLatched = false
	s.ptzEnabled = false
	s.talkEnabled = false
	s.audioEnabled = false
	s.recordEnabled = false
	s.automationEnabled = false
	return nil
}

// Snapshot 返回安全状态快照。
func (s *SafetyState) Snapshot() SafetySnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return SafetySnapshot{
		PTZEnabled:        !s.stopLatched && s.ptzEnabled,
		TalkEnabled:       !s.stopLatched && s.talkEnabled,
		AudioEnabled:      !s.stopLatched && s.audioEnabled,
		RecordEnabled:     !s.stopLatched && s.recordEnabled,
		AutomationEnabled: !s.stopLatched && s.automationEnabled,
		SafetyStopped:     s.stopLatched,
	}
}
