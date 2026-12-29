package gb28181

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
	"github.com/mickeyzzc/gb28181-go/platform"
	gbsip "github.com/mickeyzzc/gb28181-go/platform/sip"
)

// PTZ 由 control.PTZController 调用。超时和紧急停机走无会话的 stop。
func (s *Service) PTZ(ctx context.Context, id string, cmd model.PTZCommand) (err error) {
	defer func() {
		if r := recover(); r != nil {
			diagnostics.Record("gb28181", "error", fmt.Sprintf("PTZ panic recovered: %T", r))
			err = errors.New("国标云台服务异常，已保护性恢复")
		}
	}()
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

var rejection = regexp.MustCompile("device rejected: status ([456][0-9]{2}) ")

func talkRejection(err error) (string, bool) {
	if strings.Contains(err.Error(), "no usable audio") {
		return "设备的 INVITE 应答缺少可接收 UDP PCMA 8 kHz 的音频端口", true
	}
	if match := rejection.FindStringSubmatch(err.Error()); match != nil {
		code := match[1]
		return "设备拒绝音频邀请（SIP " + code + "）", code == "405" || code == "415" || code == "488" || code == "501" || code == "606"
	}
	return "音频邀请未成功，请检查 SIP 连接或手动选择语音广播", false
}

type voiceInvite struct {
	device string
	cancel context.CancelFunc
}

// Talk 通过独立的 SIP 音频会话传输 PCMA，视频预览不受启停影响。
func (s *Service) Talk(ctx context.Context, id string, on bool) (err error) {
	defer func() {
		if r := recover(); r != nil {
			diagnostics.Record("gb28181", "error", fmt.Sprintf("Talk panic recovered: %T", r))
			err = errors.New("国标对讲服务异常，已保护性恢复")
		}
	}()
	if on && !control.IsScheduledBroadcast(ctx, id, true) {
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
		if pending, ok := s.pendingVoice[id]; ok {
			pending.cancel()
			return nil
		}
		if err := s.endVoice(id); err != nil {
			return errors.New("结束国标对讲失败")
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	deviceID, err := s.onlineChannel(id)
	if err != nil {
		diagnostics.Record("gb28181", "error", "通道 "+id+" 不在线: "+err.Error())
		return err
	}
	if s.broadcasts[id].ended() {
		delete(s.broadcasts, id)
		delete(s.talks, id)
	}
	if _, waiting := s.pendingVoice[id]; waiting || s.broadcasts[id] != nil || s.server.TalkStatusFor(id).Active {
		return model.ErrConflict
	}
	mode := ctx.Value(model.TalkModeKey{})
	channels := s.devices.Channels(deviceID)
	single := len(channels) == 1 && channels[0].ID == id
	if mode == model.TalkBroadcast || (mode == model.TalkAuto && single) {
		if !single {
			diagnostics.Record("gb28181", "error", "设备有多个通道，无法使用语音广播")
			return errors.New("设备级语音广播仅适用于单通道设备，请核对目录")
		}
		diagnostics.Record("gb28181", "info", "尝试 SIP 语音广播")
		h, err := s.server.StartBroadcast(deviceID, s.cfg.ServerID, nil)
		if err != nil {
			diagnostics.Record("gb28181", "error", "语音广播 MESSAGE 发送失败")
			return errors.New("国标语音广播通知发送失败，请检查设备注册状态")
		}
		// 保留本通道的占用标记，等待回邀期间放开全局锁，使其他通道能发送音频或停止。
		wait, cancel := context.WithCancel(ctx)
		defer cancel()
		s.pendingVoice[id] = voiceInvite{device: deviceID, cancel: cancel}
		defer delete(s.pendingVoice, id)
		s.mu.RLock()
		service := s.ctx
		s.mu.RUnlock()
		ready := false
		var status int
		if service != nil {
			func() {
				s.talkMu.Unlock()
				defer s.talkMu.Lock()
				// MESSAGE 终态和音频回邀共用原有的 8 秒预算。
				deadline, stop := context.WithTimeout(wait, 8*time.Second)
				defer stop()
				unregister := context.AfterFunc(service, stop)
				defer unregister()
				status = h.WaitNotify(deadline)
				if status >= 300 {
					return
				}
				if status != 0 {
					diagnostics.Record("gb28181", "info", fmt.Sprintf("语音广播 MESSAGE 收到 SIP %d", status))
				} else if deadline.Err() == nil {
					diagnostics.Record("gb28181", "warn", "语音广播 MESSAGE 未收到最终 SIP 响应")
				}
				select {
				case <-h.Ready():
					ready = true
				case <-h.Done():
				case <-deadline.Done():
				}
			}()
		}
		if ready && wait.Err() == nil && service.Err() == nil && s.snapshotRunning() {
			b := &voiceBroadcast{handle: h, done: h.Done()}
			if b.ended() {
				return model.ErrConflict
			}
			s.broadcasts[id], s.talks[id] = b, deviceID
			return nil
		}
		_ = s.server.StopBroadcast(deviceID)
		if wait.Err() != nil {
			diagnostics.Record("gb28181", "info", "语音广播被取消")
			return wait.Err()
		}
		if service == nil || service.Err() != nil {
			return model.ErrDisabled
		}
		if status >= 300 {
			reason := fmt.Sprintf("语音广播 MESSAGE 被设备拒绝（SIP %d）", status)
			diagnostics.Record("gb28181", "error", reason)
			return errors.New("国标" + reason)
		}
		if detail := h.Failure(); detail != "" {
			reason := "语音广播 INVITE 回邀：" + detail
			diagnostics.Record("gb28181", "error", reason)
			return errors.New("国标" + reason)
		}
		if status == 0 {
			diagnostics.Record("gb28181", "error", "语音广播 MESSAGE 未匹配到最终响应，也未收到音频 INVITE")
		} else {
			diagnostics.Record("gb28181", "error", "语音广播未收到音频 INVITE")
		}
		return errors.New("国标广播未收到设备音频邀请，请检查摄像头语音广播设置和 SIP 网络")
	}
	diagnostics.Record("gb28181", "info", "通道 "+id+" 尝试 SIP 点对点音频会话")
	// Reserve only this channel during the SIP handshake. A stop request
	// can cancel it while other channels keep sending audio.
	wait, cancel := s.setupContext(ctx)
	defer cancel()
	s.pendingVoice[id] = voiceInvite{device: deviceID, cancel: cancel}
	defer delete(s.pendingVoice, id)
	func() {
		s.talkMu.Unlock()
		defer s.talkMu.Lock()
		err = s.server.StartTalkContext(wait, id, deviceID, id)
	}()
	if err != nil {
		if wait.Err() != nil {
			return wait.Err()
		}
		reason, _ := talkRejection(err)
		diagnostics.Record("gb28181", "error", "通道 "+id+" SIP 点对点失败: "+reason)
		return errors.New("国标" + reason)
	}
	if err := wait.Err(); err != nil {
		_ = s.server.StopTalk(id)
		return err
	}
	if !s.snapshotRunning() {
		_ = s.server.StopTalk(id)
		diagnostics.Record("gb28181", "error", "通道 "+id+" 建立对讲后服务已停止")
		return model.ErrDisabled
	}
	diagnostics.Record("gb28181", "info", "通道 "+id+" SIP 点对点音频会话已建立")
	s.talks[id] = deviceID
	return nil
}

type voiceBroadcast struct {
	handle  *gbsip.BroadcastHandle
	writeMu sync.Mutex
	done    <-chan struct{}
}

func (b *voiceBroadcast) ended() bool {
	if b != nil {
		select {
		case <-b.done:
			return true
		default:
		}
	}
	return false
}

// WriteTalkAudio 只接受已建立的对讲会话。帧为单声道 8kHz G.711 A-law。
func (s *Service) WriteTalkAudio(ctx context.Context, id string, alaw []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			diagnostics.Record("gb28181", "error", fmt.Sprintf("WriteTalkAudio panic recovered: %T", r))
			err = errors.New("国标音频服务异常，已保护性恢复")
		}
	}()
	scheduled := control.IsScheduledBroadcast(ctx, id, false)
	if _, err := control.RequireHumanSession(ctx); err != nil && !scheduled {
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
	if b := s.broadcasts[id]; b != nil && s.talks[id] == deviceID {
		if len(alaw)%160 != 0 || len(alaw)/160 > 16 {
			return model.ErrUnsupported
		}
		// Wait only on this channel. Stop and other devices must not queue
		// behind a slow TCP write. The handle remains tied to this dialog.
		s.talkMu.Unlock()
		defer s.talkMu.Lock()
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		wait, cancel := context.WithTimeout(ctx, time.Second+time.Duration(len(alaw)/160)*20*time.Millisecond)
		defer cancel()
		for len(alaw) > 0 {
			if b.ended() {
				return model.ErrConflict
			}
			if err := b.handle.WriteFrame(wait, alaw[:160]); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if wait.Err() != nil {
					return errors.New("国标广播音频发送超时")
				}
				if b.handle.Failure() == "" {
					return model.ErrConflict
				}
				diagnostics.Record("gb28181", "error", "国标广播 RTP 发送失败")
				return errors.New("国标广播 RTP 发送失败")
			}
			alaw = alaw[160:]
		}
		return nil
	}
	if scheduled || s.talks[id] != deviceID || !s.server.TalkStatusFor(id).Active {
		return model.ErrConflict
	}
	if err := s.server.WriteTalkAudio(id, alaw); err != nil {
		diagnostics.Record("gb28181", "error", "点对点对讲 RTP 发送失败")
		return errors.New("国标对讲 RTP 发送失败，请检查音频连接")
	}
	return nil
}

// Caller holds talkMu.
func (s *Service) endVoice(id string) error {
	deviceID := s.talks[id]
	defer delete(s.talks, id)
	if b := s.broadcasts[id]; b != nil {
		delete(s.broadcasts, id)
		if err := s.server.StopBroadcast(deviceID); err != nil {
			diagnostics.Record("gb28181", "error", "停止语音广播失败")
			return err
		}
		diagnostics.Record("gb28181", "info", "语音广播已结束")
		return nil
	}
	if err := s.server.StopTalk(id); err != nil {
		diagnostics.Record("gb28181", "error", "通道 "+id+" 停止 SIP 对讲失败: "+err.Error())
		return err
	}
	diagnostics.Record("gb28181", "info", "通道 "+id+" SIP 对讲已结束")
	return nil
}

func (s *Service) stopDeviceTalks(deviceID string) {
	s.talkMu.Lock()
	defer s.talkMu.Unlock()
	for _, pending := range s.pendingVoice {
		if deviceID == "" || pending.device == deviceID {
			pending.cancel()
		}
	}
	for id, dev := range s.talks {
		if deviceID == "" || dev == deviceID {
			_ = s.endVoice(id)
		}
	}
}
