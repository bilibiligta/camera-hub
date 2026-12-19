package gb28181

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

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
	hub        *platform.FrameHub
	cancel     func()
}

// Service 是国标平台端（SIP UAS）的生命周期封装。
// 安全边界：只接受设备注册、目录/心跳上报与视频点流；告警只转提醒。
type Service struct {
	cfg       model.GB28181Config
	store     *MemoryStore
	devices   *platform.DeviceManager
	sessions  *platform.SessionManager
	server    *gbsip.Server
	bus       *gbsip.EventBus
	source    *h264Source
	registrar StreamRegistrar
	sink      EventSink

	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.RWMutex
	running bool
	lastErr string

	playMu sync.Mutex
	plays  map[string]*playState
	alarm  chan gbsip.Event
}

// NewService 构造国标平台服务。构造阶段不监听任何端口。
func NewService(cfg model.GB28181Config, registrar StreamRegistrar, sink EventSink) (*Service, error) {
	lo, hi, err := parsePortRange(cfg.PortRange)
	if err != nil {
		return nil, err
	}
	heartbeat, err := time.ParseDuration(cfg.HeartbeatInterval)
	if err != nil || heartbeat <= 0 {
		heartbeat = platform.DefaultHeartbeatInterval
	}

	s := &Service{
		cfg:       cfg,
		store:     newMemoryStore(),
		devices:   platform.NewDeviceManager(heartbeat),
		sessions:  platform.NewSessionManager(platform.NewPortManager(uint16(lo), uint16(hi)), cfg.ServerID),
		registrar: registrar,
		sink:      sink,
		plays:     make(map[string]*playState),
		alarm:     make(chan gbsip.Event, 32),
	}
	s.source = newH264Source(cfg.StreamSourceListen)
	s.server = gbsip.NewServer(sipConfig(cfg), s.devices, s.sessions, s.store)
	s.bus = gbsip.NewEventBus(64)
	s.server.SetEventBus(s.bus)
	s.devices.SetOfflineCallback(func(deviceID string) {
		// 心跳超时只改状态，不触发任何物理动作。
		_ = s.store.MarkDeviceOffline(context.Background(), deviceID)
	})
	s.store.setCallbacks(
		func(device gbsip.GB28181Device) {
			if !s.cfg.AutoPlayOnRegister || device.Status != "online" {
				return
			}
			// 自动点流在后台执行，绝不阻塞 SIP REGISTER 事务。
			if s.snapshotRunning() {
				go func() { _, _ = s.Play(context.Background(), device.ID) }()
			}
		},
		func(channel gbsip.GB28181Channel) {
			if !s.cfg.AutoPlayOnRegister {
				return
			}
			if s.snapshotRunning() {
				go func() { _, _ = s.Play(context.Background(), channel.ID) }()
			}
		},
	)
	return s, nil
}

// Start 按配置启动 SIP 服务。未启用时直接返回，不监听端口。
func (s *Service) Start(ctx context.Context) error {
	if !s.cfg.Enabled {
		return nil
	}
	if err := validateConfig(s.cfg); err != nil {
		s.setError(err)
		return err
	}
	if err := s.source.start(); err != nil {
		s.setError(err)
		return err
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	if err := s.server.Start(serviceCtx); err != nil {
		cancel()
		_ = s.source.close()
		s.setError(err)
		return err
	}
	s.ctx, s.cancel = serviceCtx, cancel
	if err := s.bus.Subscribe(gbsip.TopicGB28181Alarm, s.alarm, 0); err != nil {
		s.setError(err)
	}
	s.mu.Lock()
	s.running, s.lastErr = true, ""
	s.mu.Unlock()
	go s.alarmLoop(serviceCtx)
	go s.cleanupLoop(serviceCtx)
	return nil
}

// Stop 停止 SIP 与本地视频源，并清理 go2rtc 中由本服务注册的流。
func (s *Service) Stop() error {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.running = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.bus.Unsubscribe(gbsip.TopicGB28181Alarm, s.alarm)
	if s.server != nil {
		_ = s.server.Stop()
	}
	s.playMu.Lock()
	names := make([]string, 0, len(s.plays))
	for _, state := range s.plays {
		names = append(names, state.streamName)
		state.cancel()
	}
	s.plays = make(map[string]*playState)
	s.playMu.Unlock()
	for _, name := range names {
		s.source.remove(name)
		if s.registrar != nil {
			_ = s.registrar.DeleteStream(context.Background(), name)
		}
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

// Play 对指定国标通道发起 INVITE，并把本地 H264 源注册进 go2rtc。
// 安全约束：只建立视频播放会话，不下发任何云台/对讲等设备控制指令。
func (s *Service) Play(ctx context.Context, channelID string) (string, error) {
	if !s.snapshotRunning() {
		return "", fmt.Errorf("GB28181 服务未运行")
	}
	if !streamNamePattern.MatchString(channelID) {
		return "", fmt.Errorf("非法的国标通道编号")
	}
	s.playMu.Lock()
	defer s.playMu.Unlock()
	if state, ok := s.plays[channelID]; ok {
		return s.registrarURL(state.streamName), nil
	}
	channel, ok := s.store.getChannel(channelID)
	if !ok {
		return "", fmt.Errorf("国标通道 %s 未注册", channelID)
	}
	device, err := s.store.GetGB28181Device(ctx, channel.DeviceID)
	if err != nil || device == nil {
		return "", fmt.Errorf("国标设备 %s 未注册", channel.DeviceID)
	}
	if device.Status != "online" {
		return "", fmt.Errorf("国标设备 %s 当前离线", device.ID)
	}
	if err := s.server.InviteChannel(device.ID, channelID); err != nil {
		return "", fmt.Errorf("国标点流失败: %w", err)
	}
	hub := s.sessions.GetHub(channelID)
	if hub == nil {
		return "", fmt.Errorf("国标通道 %s 没有可用的媒体会话", channelID)
	}
	streamName := "gb28181-" + channelID
	s.source.ensure(streamName)
	// 这里只保留取消函数；真正的 HTTP 订阅由 go2rtc 拉取时由 handleStream 建立。
	_, cancel := s.source.subscribe(streamName)
	if err := hub.Subscribe("gb28181-h264", func(_ int64, au [][]byte, isIDR bool) {
		s.source.publish(streamName, au, isIDR)
	}); err != nil {
		cancel()
		return "", fmt.Errorf("订阅国标视频流失败: %w", err)
	}
	if s.registrar != nil {
		if err := s.registrar.EnsureStream(ctx, streamName, s.source.url(streamName)); err != nil {
			hub.Unsubscribe("gb28181-h264")
			cancel()
			s.source.remove(streamName)
			return "", fmt.Errorf("注册 go2rtc 流失败: %w", err)
		}
	}
	s.plays[channelID] = &playState{
		deviceID:   device.ID,
		streamName: streamName,
		hub:        hub,
		cancel:     cancel,
	}
	return s.registrarURL(streamName), nil
}

// streamURL 返回通道当前已注册的播放地址。
func (s *Service) streamURL(channelID string) string {
	s.playMu.Lock()
	state := s.plays[channelID]
	s.playMu.Unlock()
	if state == nil {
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

// cleanupLoop 在会话结束（设备 BYE / 离线）后回收本地流与 go2rtc 注册。
func (s *Service) cleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.playMu.Lock()
			entries := make(map[string]*playState, len(s.plays))
			for channelID, state := range s.plays {
				entries[channelID] = state
			}
			s.playMu.Unlock()
			for channelID, state := range entries {
				channel, ok := s.devices.FindChannel(state.deviceID, channelID)
				if ok && channel.Status.Load() == platform.ChannelPlaying {
					continue
				}
				s.cleanup(channelID, state)
			}
		}
	}
}

// cleanup 回收单个通道的流资源。
func (s *Service) cleanup(channelID string, state *playState) {
	s.playMu.Lock()
	if current := s.plays[channelID]; current != state {
		s.playMu.Unlock()
		return
	}
	delete(s.plays, channelID)
	s.playMu.Unlock()
	state.hub.Unsubscribe("gb28181-h264")
	state.cancel()
	s.source.remove(state.streamName)
	if s.registrar != nil {
		_ = s.registrar.DeleteStream(context.Background(), state.streamName)
	}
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
