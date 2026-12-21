package gb28181

import (
	"context"
	"errors"
	"math"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"github.com/mickeyzzc/gb28181-go/platform"
)

// PTZ 由 control.PTZController 调用。超时和紧急停机走无会话的 stop。
func (s *Service) PTZ(ctx context.Context, id string, cmd model.PTZCommand) error {
	if !cmd.Direction.Valid() || math.IsNaN(cmd.Speed) || math.IsInf(cmd.Speed, 0) {
		return model.ErrUnsupported
	}
	if cmd.Direction != model.PTZStop {
		if _, err := control.RequireHumanSession(ctx); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if !s.beginOperation() {
		return model.ErrDisabled
	}
	defer s.active.Done()
	if _, err := s.onlineChannel(id); err != nil {
		return err
	}
	direction := string(cmd.Direction)
	speed := byte(max(1, math.Round(min(1, cmd.Speed)*255)))
	switch cmd.Direction {
	case model.PTZIn, model.PTZOut:
		direction = platform.DirZoomIn
		if cmd.Direction == model.PTZOut {
			direction = platform.DirZoomOut
		}
		speed = byte(max(1, math.Round(min(1, cmd.Speed)*15))) << 4
	case model.PTZStop:
		speed = 0
	}
	if err := s.ptz.SendPTZ(id, direction, speed); err != nil {
		return errors.New("发送国标云台指令失败，请检查设备连接")
	}
	return nil
}

// Talk 通过独立的 SIP 音频会话传输 PCMA，视频预览不受启停影响。
func (s *Service) Talk(ctx context.Context, id string, on bool) error {
	if on {
		if _, err := control.RequireHumanSession(ctx); err != nil {
			return err
		}
	}
	if !s.beginOperation() {
		return model.ErrDisabled
	}
	defer s.active.Done()
	s.talkMu.Lock()
	defer s.talkMu.Unlock()
	if !on {
		delete(s.talks, id)
		if err := s.server.StopTalk(id); err != nil {
			return errors.New("结束国标对讲失败")
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	deviceID, err := s.onlineChannel(id)
	if err != nil {
		return err
	}
	if s.server.TalkStatusFor(id).Active {
		return model.ErrConflict
	}
	if err := s.server.StartTalk(id, deviceID, id); err != nil {
		return errors.New("国标对讲建立失败，请检查设备是否支持 SIP 音频会话")
	}
	if err := ctx.Err(); err != nil {
		_ = s.server.StopTalk(id)
		return err
	}
	if !s.snapshotRunning() {
		_ = s.server.StopTalk(id)
		return model.ErrDisabled
	}
	s.talks[id] = deviceID
	return nil
}

// WriteTalkAudio 只接受已建立的对讲会话。帧为单声道 8kHz G.711 A-law。
func (s *Service) WriteTalkAudio(ctx context.Context, id string, alaw []byte) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(alaw) == 0 || len(alaw) > 8192 {
		return model.ErrUnsupported
	}
	if !s.beginOperation() {
		return model.ErrDisabled
	}
	defer s.active.Done()
	s.talkMu.Lock()
	defer s.talkMu.Unlock()
	deviceID, err := s.onlineChannel(id)
	if err != nil {
		return err
	}
	if s.talks[id] != deviceID || !s.server.TalkStatusFor(id).Active {
		return model.ErrConflict
	}
	s.server.WriteTalkAudio(id, alaw)
	return nil
}

func (s *Service) stopDeviceTalks(deviceID string) {
	s.talkMu.Lock()
	defer s.talkMu.Unlock()
	for id, dev := range s.talks {
		if deviceID == "" || dev == deviceID {
			_ = s.server.StopTalk(id)
			delete(s.talks, id)
		}
	}
}
