package control

import (
	"context"
	"errors"
	"testing"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

type scheduledScopeProbe struct {
	protocol.GBPlatform
	t               *testing.T
	opened, written context.Context
}

func (p *scheduledScopeProbe) check(ctx context.Context, channel string, opening bool) {
	p.t.Helper()
	direct := context.WithValue(ctx, model.TalkModeKey{}, model.TalkAuto)
	if IsHumanSession(ctx) || !IsScheduledBroadcast(ctx, channel, opening) ||
		IsScheduledBroadcast(ctx, "other", opening) || IsScheduledBroadcast(ctx, channel, !opening) ||
		IsScheduledBroadcast(direct, channel, opening) {
		p.t.Fatal("scheduled authority crossed channel, mode, role or operation boundary")
	}
}

func (p *scheduledScopeProbe) Talk(ctx context.Context, channel string, on bool) error {
	if on {
		p.check(ctx, channel, true)
		p.opened = ctx
	}
	return nil
}

func (p *scheduledScopeProbe) WriteTalkAudio(ctx context.Context, channel string, _ []byte) error {
	p.check(ctx, channel, false)
	p.written = ctx
	return nil
}

func TestScheduledBroadcastScopedAuthority(t *testing.T) {
	cfg := model.DeviceConfig{ID: "local", Protocol: model.ProtocolGB28181, Enabled: true, GB28181Channel: "channel", Capabilities: model.Capabilities{Talk: true}}
	a := protocol.NewGB28181Adapter(cfg, nil, nil)
	defer a.Close()
	probe := &scheduledScopeProbe{t: t}
	a.SetPlatform(probe)
	c := NewTalkController(map[string]protocol.Adapter{cfg.ID: a}, NewSafetyState(), model.SafetyConfig{}, nil)
	ctx := t.Context()
	h, err := c.StartScheduled(ctx, cfg.ID, "broadcast-task:test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.StopScheduled(h)
	frame := make([]byte, 160)
	if err := c.WriteScheduled(ctx, h, frame); err != nil {
		t.Fatal(err)
	}
	if probe.opened.Err() == nil || probe.written.Err() == nil || IsScheduledBroadcast(probe.written, "channel", false) {
		t.Fatal("operation authorization outlived its call")
	}
	c.StopScheduled(h)
	if !errors.Is(c.WriteScheduled(ctx, h, frame), ErrScheduledClosed) {
		t.Fatal("released broadcast handle still accepted audio")
	}
}
