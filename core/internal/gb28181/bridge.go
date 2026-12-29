package gb28181

import (
	"camera-hub/internal/model"
	"github.com/mickeyzzc/gb28181-go/platform"
	gbsip "github.com/mickeyzzc/gb28181-go/platform/sip"
)

// 只有通过 Play 创建的会话有媒体接收器。仅订阅库的 FrameHub 收不到 PS 音频，
// 因此在 INVITE 分配 RTP 接收器前，通过 CameraEnroller 同时绑定两种回调。
type mediaBridge struct{ s *Service }

var _ gbsip.CameraEnroller = mediaBridge{}

func (b mediaBridge) state(id string) *playState {
	b.s.playMu.Lock()
	defer b.s.playMu.Unlock()
	return b.s.plays[id]
}

func (b mediaBridge) GB28181CameraIDByChannel(deviceID, id string) (string, bool) {
	if p := b.state(id); p != nil && p.deviceID == deviceID {
		return id, true
	}
	return "", false
}

func (b mediaBridge) GB28181NALUWriter(id string) func([][]byte, int64, bool) {
	p := b.state(id)
	if p == nil {
		return nil
	}
	return func(au [][]byte, pts int64, key bool) {
		// 在接收器的 AU 回调内读取其编码，和解复用处于同一临界区。
		receiver := b.s.sessions.GetReceiver(id)
		if receiver != nil {
			p.feed.video(au, pts, key, receiver.Codec() == "h265")
		}
	}
}

func (b mediaBridge) GB28181AudioWriter(id string) func(string, []byte, []byte, int64, int) {
	if p := b.state(id); p != nil {
		return p.feed.audio
	}
	return nil
}

// 目录和元数据由 MemoryStore 管理。录像复用 Hub 的统一录像器，
// 这里不要求库创建摄像头、操作存储或自动发起回放。
func (mediaBridge) EnsureGB28181Camera(string, string, string, string) error { return nil }
func (mediaBridge) OnGB28181Invite(string)                                   {}

// Release voice on heartbeat timeout, explicit OFF, deregistration and
// signaling address changes. A preview BYE alone must not end talk.
func (b mediaBridge) OnGB28181DeviceOffline(deviceID string) {
	b.s.stopDeviceTalks(deviceID)
}

// Wake readers promptly on a remote BYE. A later INVITE may already own
// the channel when this notification arrives, so check ownership first.
func (b mediaBridge) OnGB28181Bye(id string) {
	b.s.playMu.Lock()
	p := b.s.plays[id]
	ended := p != nil && p.ready && b.s.sessions.GetReceiver(id) == nil
	b.s.playMu.Unlock()
	if ended {
		p.feed.close()
	}
}

func (mediaBridge) NewGB28181PlaybackSink(string) (platform.AUWriter, error) {
	return nil, model.ErrUnsupported
}
func (mediaBridge) GB28181PlaybackAudioWriter(string) func(string, []byte, []byte, int64, int) {
	return nil
}
func (mediaBridge) UpdateGB28181DeviceMeta(string, string, string) error { return nil }
func (mediaBridge) ArchiveGB28181Camera(string, string) error            { return nil }
func (mediaBridge) GB28181RecordingWanted(string, string) bool           { return false }
func (mediaBridge) GB28181SubChannelID(string, string) string            { return "" }
func (mediaBridge) SetGB28181SubChannel(string, string, string) error    { return nil }
