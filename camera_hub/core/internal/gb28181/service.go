package gb28181

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
	"github.com/mickeyzzc/gb28181-go/platform"
	gbsip "github.com/mickeyzzc/gb28181-go/platform/sip"
)

// EventSink 只暴露事件注入能力。国标告警通过它转成"提醒"，不接触任何执行器。
type EventSink interface {
	Emit(event model.Event)
}

// StreamRegistrar 复用现有 go2rtc 客户端的注册能力。
type StreamRegistrar interface {
	EnsureStream(ctx context.Context, name, source string) error
	DeleteStream(ctx context.Context, name string) error
	StreamURL(name string) string
}

// ChannelView 是 REST 暴露的国标通道快照。
type ChannelView struct {
	ID        string `json:"id"`
	DeviceID  string `json:"device_id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	CameraID  string `json:"camera_id"`
	StreamURL string `json:"stream_url"`
}

// DeviceView 是 REST 暴露的国标设备快照。
type DeviceView struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	Manufacturer  string        `json:"manufacturer"`
	Model         string        `json:"model"`
	Status        string        `json:"status"`
	RegisteredAt  time.Time     `json:"registered_at"`
	LastKeepalive time.Time     `json:"last_keepalive"`
	Channels      []ChannelView `json:"channels"`
}

// StatusView 是国标服务状态快照。注意：不含密码字段。
type StatusView struct {
	Enabled            bool         `json:"enabled"`
	Running            bool         `json:"running"`
	SIPHost            string       `json:"sip_host"`
	SIPPort            string       `json:"sip_port"`
	SIPListen          string       `json:"sip_listen"`
	ServerID           string       `json:"server_id"`
	Realm              string       `json:"realm"`
	Transport          string       `json:"transport"`
	Devices            []DeviceView `json:"devices"`
	DeviceCount        int          `json:"device_count"`
	OnlineCount        int          `json:"online_count"`
	StreamSourceListen string       `json:"stream_source_listen"`
	AutoPlayOnRegister bool         `json:"auto_play_on_register"`
	LastError          string       `json:"last_error,omitempty"`
}

type playState struct {
	deviceID   string
	streamName string
	feed       *broadcaster
	ready      bool
	registered bool
	started    time.Time
}

// Service 是国标平台端（SIP UAS）的生命周期封装。
// 安全边界：告警只转提醒，人工控制与注册、点流、告警路径分离。
type Service struct {
	cfg          model.GB28181Config
	store        *MemoryStore
	devices      *platform.DeviceManager
	sessions     *platform.SessionManager
	server       *gbsip.Server
	bus          *gbsip.EventBus
	source       *mediaSource
	ptz          *platform.PTZController
	talkMu       sync.Mutex
	pendingVoice map[string]voiceInvite
	talks        map[string]string
	broadcasts   map[string]chan []byte
	registrar    StreamRegistrar
	sink         EventSink

	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.RWMutex
	running bool
	lastErr string

	lifecycle    sync.Mutex
	active       sync.WaitGroup
	channelLocks sync.Map
	playMu       sync.Mutex
	plays        map[string]*playState
	alarm        chan gbsip.Event
}

// NewService 构造国标平台服务。构造阶段不监听任何端口。
func NewService(cfg model.GB28181Config, registrar StreamRegistrar, sink EventSink) (*Service, error) {
	lo, hi, err := parsePortRange(cfg.PortRange)
	if err != nil {
		return nil, err
	}
	cfg.PortRange = fmt.Sprintf("%d-%d", lo, hi)
	heartbeat, err := time.ParseDuration(cfg.HeartbeatInterval)
	if err != nil || heartbeat <= 0 {
		heartbeat = platform.DefaultHeartbeatInterval
	}

	s := &Service{
		cfg:          cfg,
		store:        newMemoryStore(),
		devices:      platform.NewDeviceManager(heartbeat),
		sessions:     platform.NewSessionManager(platform.NewPortManager(uint16(lo), uint16(hi)), cfg.ServerID),
		registrar:    registrar,
		sink:         sink,
		plays:        make(map[string]*playState),
		talks:        make(map[string]string),
		pendingVoice: make(map[string]voiceInvite),
		broadcasts:   make(map[string]chan []byte),
		alarm:        make(chan gbsip.Event, 32),
	}
	s.source = newMediaSource(cfg.StreamSourceListen)
	s.server = gbsip.NewServer(sipConfig(cfg), s.devices, s.sessions, s.store)
	s.server.SetCameraEnroller(mediaBridge{s})
	s.ptz = platform.NewPTZController(s.devices, s.server)
	s.bus = gbsip.NewEventBus(64)
	s.server.SetEventBus(s.bus)
	s.devices.SetOfflineCallback(func(deviceID string) {
		diagnostics.Record("gb28181", "warn", "设备 "+deviceID+" SIP 心跳超时，已标记离线")
		_ = s.store.MarkDeviceOffline(context.Background(), deviceID)
		s.server.OnDeviceOffline(deviceID)
		s.stopDeviceTalks(deviceID)
	})
	s.store.setCallbacks(
		func(device gbsip.GB28181Device) {
			if !s.cfg.AutoPlayOnRegister || device.Status != "online" {
				return
			}
			// 重连时恢复已有目录，新设备由下方的目录回调处理。
			for _, ch := range s.devices.Channels(device.ID) {
				if _, known := s.store.getChannel(ch.ID); known {
					s.autoPlay(ch.ID, ch.ID == device.ID)
				}
			}
		},
		func(channel gbsip.GB28181Channel) {
			if !s.cfg.AutoPlayOnRegister {
				return
			}
			s.autoPlay(channel.ID, channel.ID == channel.DeviceID)
		},
	)
	return s, nil
}

// Start 按配置启动 SIP 服务。未启用时直接返回，不监听端口。
func (s *Service) Start(ctx context.Context) error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if !s.cfg.Enabled || s.snapshotRunning() {
		return nil
	}
	if err := validateConfig(s.cfg); err != nil {
		s.setError(err)
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	filterProtocolLogs()
	if err := s.source.start(); err != nil {
		diagnostics.Record("gb28181", "error", "RTP 源监听启动失败: "+err.Error())
		s.setError(err)
		return err
	}
	if err := checkSIPListeners(s.cfg.SIPListen); err != nil {
		diagnostics.Record("gb28181", "error", "SIP 监听地址不可用: "+err.Error())
		_ = s.source.close()
		s.setError(err)
		return err
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	if err := s.server.Start(serviceCtx); err != nil {
		diagnostics.Record("gb28181", "error", "SIP 服务启动失败: "+err.Error())
		cancel()
		_ = s.source.close()
		err = errors.New("GB28181 SIP 服务启动失败，请检查信令配置和端口占用")
		s.setError(err)
		return err
	}
	if err := s.bus.Subscribe(gbsip.TopicGB28181Alarm, s.alarm, 0); err != nil {
		s.setError(err)
	}
	s.mu.Lock()
	s.ctx, s.cancel = serviceCtx, cancel
	s.running, s.lastErr = true, ""
	s.mu.Unlock()
	diagnostics.Record("gb28181", "info", "GB28181 SIP 服务已启动")
	go s.alarmLoop(serviceCtx)
	go s.cleanupLoop(serviceCtx)
	// 上游只取消心跳和目录任务，SIP 监听器仍需显式 Stop。
	// 检查本轮上下文，避免旧轮次的延迟取消误关重启后的服务。
	context.AfterFunc(serviceCtx, func() {
		s.lifecycle.Lock()
		defer s.lifecycle.Unlock()
		if s.ctx == serviceCtx {
			_ = s.stopLocked()
		}
	})
	return nil
}

// Stop 停止 SIP 与本地视频源，并清理 go2rtc 中由本服务注册的流。
func (s *Service) Stop() error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	return s.stopLocked()
}

func (s *Service) stopLocked() error {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return nil
	}
	cancel := s.cancel
	s.ctx, s.cancel = nil, nil
	s.running = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.active.Wait()
	s.bus.Unsubscribe(gbsip.TopicGB28181Alarm, s.alarm)
	s.stopDeviceTalks("")
	s.server.ByeAllSessions()
	_ = s.server.Stop()
	s.sessions.StopAll()
	s.playMu.Lock()
	names := make(map[string]bool, len(s.plays))
	for _, state := range s.plays {
		names[state.streamName] = state.registered
	}
	s.plays = make(map[string]*playState)
	s.playMu.Unlock()
	for name, registered := range names {
		s.source.remove(name)
		if registered {
			s.deleteStream(name)
		}
	}
	for _, dev := range s.devices.AllDevices() {
		s.devices.Unregister(dev.ID)
		_ = s.store.DeleteGB28181Device(context.Background(), dev.ID)
	}
	return s.source.close()
}

// Devices 返回已注册设备及目录的快照。
func (s *Service) Devices() []DeviceView {
	devices, err := s.store.ListGB28181Devices(context.Background())
	if err != nil {
		return []DeviceView{}
	}
	out := make([]DeviceView, 0, len(devices))
	for _, device := range devices {
		view := DeviceView{
			ID:            device.ID,
			Name:          device.Name,
			Manufacturer:  device.Manufacturer,
			Model:         device.Model,
			Status:        device.Status,
			RegisteredAt:  device.RegisteredAt,
			LastKeepalive: device.LastKeepalive,
			Channels:      []ChannelView{},
		}
		channels, err := s.store.ListGB28181Channels(context.Background(), device.ID)
		if err == nil {
			for _, channel := range channels {
				if ch, ok := s.devices.FindChannel(device.ID, channel.ID); ok {
					channel.Status = "idle"
					switch ch.Status.Load() {
					case platform.ChannelInviting:
						channel.Status = "inviting"
					case platform.ChannelPlaying:
						channel.Status = "playing"
					}
				}
				view.Channels = append(view.Channels, ChannelView{
					ID:        channel.ID,
					DeviceID:  channel.DeviceID,
					Name:      channel.Name,
					Status:    channel.Status,
					CameraID:  channel.CameraID,
					StreamURL: s.streamURL(channel.ID),
				})
			}
		}
		out = append(out, view)
	}
	return out
}

// Status 返回服务状态快照，供前端展示。
func (s *Service) Status() StatusView {
	views := s.Devices()
	host, port, _ := net.SplitHostPort(s.cfg.SIPListen)
	if host == "" {
		host = "0.0.0.0"
	}
	s.mu.RLock()
	running, lastErr := s.running, s.lastErr
	s.mu.RUnlock()
	online := 0
	for _, view := range views {
		if view.Status == "online" {
			online++
		}
	}
	return StatusView{
		Enabled:            s.cfg.Enabled,
		Running:            running,
		SIPHost:            host,
		SIPPort:            port,
		SIPListen:          s.cfg.SIPListen,
		ServerID:           s.cfg.ServerID,
		Realm:              s.cfg.Realm,
		Transport:          s.cfg.MediaTransport,
		Devices:            views,
		DeviceCount:        len(views),
		OnlineCount:        online,
		StreamSourceListen: s.cfg.StreamSourceListen,
		AutoPlayOnRegister: s.cfg.AutoPlayOnRegister,
		LastError:          lastErr,
	}
}

// autoPlay 延迟使用设备自身通道，给具有真实通道目录的 NVR 留出应答时间。
func (s *Service) autoPlay(id string, fallback bool) {
	s.mu.RLock()
	ctx, running := s.ctx, s.running
	s.mu.RUnlock()
	if !running {
		return
	}
	go func() {
		if fallback {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		_, _ = s.Play(ctx, id)
	}()
}

// beginOperation 与 Stop 串行获取运行状态，避免关停后又注册新流。
func (s *Service) beginOperation() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.running || s.ctx.Err() != nil {
		return false
	}
	s.active.Add(1)
	return true
}

func (s *Service) onlineChannel(channelID string) (string, error) {
	if !streamNamePattern.MatchString(channelID) {
		return "", model.ErrNotFound
	}
	ch, ok := s.store.getChannel(channelID)
	if !ok {
		return "", model.ErrNotFound
	}
	d, ok := s.devices.Device(ch.DeviceID)
	if !ok || d.Status.Load() != platform.DeviceOnline {
		return "", fmt.Errorf("国标设备当前离线")
	}
	if _, ok := s.devices.FindChannel(ch.DeviceID, channelID); !ok {
		return "", model.ErrNotFound
	}
	return ch.DeviceID, nil
}

func (s *Service) channelLock(channelID string) *sync.Mutex {
	lock, _ := s.channelLocks.LoadOrStore(channelID, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

// Play 只建立媒体会话。同一通道串行，其他设备、快照和告警不等待 INVITE。
func (s *Service) Play(ctx context.Context, channelID string) (string, error) {
	return s.openMedia(ctx, channelID, true)
}

// 调用方持有通道锁。录像直接读取本机 TS，同一 SIP 会话可按需追加浏览器中继。
func (s *Service) mediaURL(ctx context.Context, state *playState, relay bool) (string, error) {
	state.feed.requested()
	if !relay {
		return s.source.url(state.streamName), nil
	}
	if s.registrar != nil && !state.registered {
		if err := s.registrar.EnsureStream(ctx, state.streamName, s.source.url(state.streamName)); err != nil {
			return "", errors.New("注册 go2rtc 流失败，请检查媒体服务状态")
		}
		s.playMu.Lock()
		state.registered = true
		s.playMu.Unlock()
	}
	return s.registrarURL(state.streamName), nil
}

func (s *Service) openMedia(ctx context.Context, channelID string, relay bool) (string, error) {
	if !s.beginOperation() {
		return "", fmt.Errorf("GB28181 服务未运行")
	}
	defer s.active.Done()
	if _, err := s.onlineChannel(channelID); err != nil {
		return "", err
	}
	lock := s.channelLock(channelID)
	lock.Lock()
	defer lock.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !s.snapshotRunning() {
		return "", model.ErrDisabled
	}
	deviceID, err := s.onlineChannel(channelID)
	if err != nil {
		return "", err
	}
	s.playMu.Lock()
	state := s.plays[channelID]
	s.playMu.Unlock()
	if state != nil && state.deviceID == deviceID && s.sessions.GetReceiver(channelID) != nil {
		return s.mediaURL(ctx, state, relay)
	}
	if state != nil {
		if state.deviceID == deviceID && s.live(channelID, state) {
			return s.mediaURL(ctx, state, relay)
		}
		s.release(channelID, state)
	}
	// 上游看门狗在重试前有等待期，旧播放任务可能已在此期间被卸载。
	// 未绑定回调的接收器不能直接复用，否则新观众收不到帧。
	if s.sessions.GetReceiver(channelID) != nil {
		_ = s.sessions.Bye(channelID)
	}
	name := "gb28181-" + channelID
	state = &playState{deviceID: deviceID, streamName: name, feed: s.source.ensure(name), started: time.Now()}
	// 在 INVITE 前绑定回调，保留 ACK 后立即到达的第一个 IDR 和音频。
	s.playMu.Lock()
	s.plays[channelID] = state
	s.playMu.Unlock()
	if err := s.server.InviteChannel(deviceID, channelID); err != nil {
		s.release(channelID, state)
		if errors.Is(err, platform.ErrNoAvailablePorts) {
			return "", errors.New("国标 RTP 端口池已用尽")
		}
		return "", errors.New("国标点流失败，请检查设备响应和媒体传输方式")
	}
	if err := ctx.Err(); err != nil {
		s.release(channelID, state)
		return "", err
	}
	if !s.snapshotRunning() || s.sessions.GetReceiver(channelID) == nil {
		s.release(channelID, state)
		return "", fmt.Errorf("国标媒体会话已结束")
	}
	url, err := s.mediaURL(ctx, state, relay)
	if err != nil {
		s.release(channelID, state)
		return "", err
	}
	s.playMu.Lock()
	state.ready = true
	s.playMu.Unlock()
	return url, nil
}

// SourceURL 返回本机 MPEG-TS，单独录像时不启动浏览器媒体中继。
func (s *Service) SourceURL(ctx context.Context, channelID string) (string, error) {
	return s.openMedia(ctx, channelID, false)
}

func (s *Service) streamURL(channelID string) string {
	s.playMu.Lock()
	defer s.playMu.Unlock()
	state := s.plays[channelID]
	if state == nil || !state.ready || !state.registered || s.sessions.GetReceiver(channelID) == nil {
		return ""
	}
	return s.registrarURL(state.streamName)
}

// registrarURL 返回 go2rtc WebRTC 播放地址。
func (s *Service) registrarURL(streamName string) string {
	if s.registrar == nil {
		return ""
	}
	return s.registrar.StreamURL(streamName)
}

// alarmLoop 把国标告警转成提醒事件。
// 安全约束：这里只 emit 提醒，绝不调用任何控制器，也不自动点流或录像。
func (s *Service) alarmLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case evt := <-s.alarm:
			alarm, ok := evt.Data.(gbsip.GB28181AlarmEvent)
			if !ok || s.sink == nil {
				continue
			}
			at := alarm.ReceivedAt
			if at.IsZero() {
				at = time.Now()
			}
			s.sink.Emit(model.Event{
				DeviceID:  alarm.DeviceID,
				Type:      model.EventGB28181Alarm,
				Timestamp: at,
				Data: map[string]interface{}{
					"channel_id": alarm.ChannelID,
					"priority":   alarm.AlarmPriority,
					"method":     alarm.AlarmMethod,
					"type":       alarm.AlarmType,
					"time":       alarm.AlarmTime,
					"message":    alarm.AlarmDescription,
					"source":     "gb28181",
				},
			})
		}
	}
}

func (s *Service) live(channelID string, state *playState) bool {
	d, ok := s.devices.Device(state.deviceID)
	if !ok || d.Status.Load() != platform.DeviceOnline {
		return false
	}
	if _, ok := s.devices.FindChannel(state.deviceID, channelID); !ok {
		return false
	}
	rcv := s.sessions.GetReceiver(channelID)
	return rcv != nil && (rcv.HasReceivedRTP() || time.Since(state.started) < 15*time.Second)
}

// cleanupLoop 回收设备 BYE、离线、未送流及所有下游都已离开的会话。
func (s *Service) cleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.reap()
		}
	}
}

func (s *Service) reap() {
	s.reapAt(time.Now())
}

func (s *Service) reapAt(now time.Time) {
	if !s.beginOperation() {
		return
	}
	defer s.active.Done()
	s.playMu.Lock()
	entries := make(map[string]*playState, len(s.plays))
	for id, p := range s.plays {
		if p.ready {
			entries[id] = p
		}
	}
	s.playMu.Unlock()
	for id, p := range entries {
		lock := s.channelLock(id)
		if !lock.TryLock() {
			continue
		}
		if !s.live(id, p) || p.feed.retireIfIdle(now) {
			s.release(id, p)
		}
		lock.Unlock()
	}
	// 库自身的延迟重试可能在最后一名读者退出并回收后才建立接收器。
	// 此时已没有对应的应用播放任务，必须单独终止，避免后台持续拉流。
	for _, id := range s.sessions.ChannelIDs() {
		lock := s.channelLock(id)
		if !lock.TryLock() {
			continue
		}
		s.playMu.Lock()
		_, owned := s.plays[id]
		s.playMu.Unlock()
		if !owned {
			_ = s.sessions.Bye(id)
		}
		lock.Unlock()
	}
	s.talkMu.Lock()
	for id := range s.talks {
		if _, err := s.onlineChannel(id); err != nil || (s.broadcasts[id] == nil && !s.server.TalkStatusFor(id).Active) {
			_ = s.endVoice(id)
		}
	}
	s.talkMu.Unlock()
}

// release 在通道锁内调用，保证旧会话不会删掉后继会话的 go2rtc 注册。
func (s *Service) release(channelID string, state *playState) {
	s.playMu.Lock()
	if s.plays[channelID] != state {
		s.playMu.Unlock()
		return
	}
	delete(s.plays, channelID)
	s.playMu.Unlock()
	_ = s.server.ByeChannel(state.deviceID, channelID)
	s.source.remove(state.streamName)
	if state.registered {
		s.deleteStream(state.streamName)
	}
}

func (s *Service) deleteStream(name string) {
	if s.registrar == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.registrar.DeleteStream(ctx, name)
}

// snapshotRunning 读取运行标记。
func (s *Service) snapshotRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// setError 记录启动错误（不含凭据）。
func (s *Service) setError(err error) {
	s.mu.Lock()
	s.lastErr = err.Error()
	s.mu.Unlock()
}
