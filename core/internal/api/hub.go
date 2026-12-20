package api

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"camera-hub/internal/algorithm"
	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	"camera-hub/internal/record"
)

// recentEventLimit 是最近事件缓冲上限，避免长时间运行内存无限增长。
const recentEventLimit = 200

// Hub 组装所有子系统，是 REST 层与底层协议/控制/录像/算法之间的唯一中介。
type Hub struct {
	config *model.Config

	mu       sync.RWMutex
	devices  map[string]*model.Device
	adapters map[string]protocol.Adapter
	configs  map[string]model.DeviceConfig

	// 本地持久化：设备配置（含凭据）与可写设置，均 0600 落 /data，不上传云端。
	deviceStore     *deviceStore
	settingsStore   *settingsStore
	algorithmConfig model.AlgorithmConfig

	safety      *control.SafetyState
	controlLock *control.ControlLock
	ptz         *control.PTZController
	audio       *control.AudioController
	talk        *control.TalkController
	recorder    *record.Recorder
	algorithms  *algorithm.Registry
	router      *algorithm.EventRouter
	publisher   Publisher
	go2rtc      *protocol.Go2RTCClient

	transcode        model.TranscodeConfig
	transcodeLimiter *protocol.TranscodeLimiter

	events      chan model.Event
	subMu       sync.Mutex
	subscribers map[chan model.Event]struct{}

	// recentEvents 是最近事件的环形缓冲，供 /api/v1/events/list 一次性快照读取，
	// 与 SSE 长连接 /api/v1/events 分工：列表用于页面初始化，SSE 用于增量推送。
	recentMu     sync.RWMutex
	recentEvents []model.Event

	// 事件规则只控制"是否产生提醒/录像"，绝不驱动执行器。
	rulesMu sync.RWMutex
	rules   map[string]bool
}

// mqttReminderSink 把提醒发布到本地 MQTT；无网络依赖，MQTT 未启用时为 Noop。
type mqttReminderSink struct {
	publisher Publisher
}

func (s *mqttReminderSink) Notify(ctx context.Context, reminder algorithm.Reminder) error {
	return s.publisher.Publish(TopicReminders+reminder.DeviceID, reminder)
}

// NewHub 构造并组装 Hub。
// 注意：构造过程不调用任何执行器、不注册流、不联网，满足冷启动默认安全态。
func NewHub(cfg *model.Config, publisher Publisher) (*Hub, error) {
	if cfg == nil {
		return nil, fmt.Errorf("配置为空")
	}
	client, err := control.NewEgressHTTPClient(cfg.Safety.EgressAllowlist)
	if err != nil {
		return nil, err
	}
	go2rtc := &protocol.Go2RTCClient{BaseURL: cfg.Go2RTC.APIURL, HTTP: client}

	// 运行期设置覆盖配置文件：录像路径、兜底配额、算法配置。
	settingsStore := newSettingsStore(cfg.SettingsFile)
	if stored, err := settingsStore.load(); err != nil {
		return nil, err
	} else if stored != nil {
		if stored.RecordingPath != "" {
			cfg.Record.Dir = stored.RecordingPath
		}
		if stored.Record.Days > 0 {
			cfg.Record.Days = stored.Record.Days
		}
		if stored.Record.MaxGB > 0 {
			cfg.Record.MaxGB = stored.Record.MaxGB
		}
		cfg.Algorithms = model.NormalizeAlgorithm(stored.Algorithms)
	}
	// 设备列表优先取本地持久化文件（用户通过 API 添加的真实设备），
	// 文件不存在时才回退到配置文件里的静态设备。
	deviceStore := newDeviceStore(cfg.DevicesFile)
	if storedDevices, err := deviceStore.load(); err != nil {
		return nil, err
	} else if storedDevices != nil {
		cfg.Devices = storedDevices
	}

	h := &Hub{
		config:           cfg,
		devices:          make(map[string]*model.Device),
		adapters:         make(map[string]protocol.Adapter),
		configs:          make(map[string]model.DeviceConfig),
		deviceStore:      deviceStore,
		settingsStore:    settingsStore,
		algorithmConfig:  cfg.Algorithms,
		safety:           control.NewSafetyState(),
		controlLock:      &control.ControlLock{},
		publisher:        publisher,
		go2rtc:           go2rtc,
		transcode:        cfg.Transcode,
		transcodeLimiter: protocol.NewTranscodeLimiter(cfg.Transcode.MaxConcurrent),
		events:           make(chan model.Event, 64),
		subscribers:      make(map[chan model.Event]struct{}),
		recentEvents:     make([]model.Event, 0, recentEventLimit),
		rules:            make(map[string]bool),
	}
	h.ptz = control.NewPTZController(h.adapters, h.safety, cfg.Safety, h.controlLock)
	h.audio = control.NewAudioController(h.adapters, h.safety)
	h.talk = control.NewTalkController(h.adapters, h.safety, cfg.Safety, h.controlLock)
	h.recorder = record.NewRecorder(h.adapters, h.safety, cfg.Record)
	h.algorithms = algorithm.NewRegistry(h.safety)
	h.algorithms.SetEnabledInternal(cfg.Algorithms.Enabled)
	h.router = algorithm.NewEventRouter(&mqttReminderSink{publisher: publisher})

	for _, deviceConfig := range cfg.Devices {
		adapter, err := protocol.NewAdapter(deviceConfig, client, go2rtc, h.transcode, h.transcodeLimiter)
		if err != nil {
			return nil, err
		}
		h.devices[deviceConfig.ID] = adapter.Device()
		h.adapters[deviceConfig.ID] = adapter
		h.configs[deviceConfig.ID] = deviceConfig
		h.recorder.SetPlan(model.RecordingPlan{
			DeviceID:      deviceConfig.ID,
			Enabled:       true,
			RetentionDays: deviceConfig.RetentionDays,
			MaxBytes:      deviceConfig.MaxBytes,
		})
		if deviceConfig.Protocol == model.ProtocolONVIF && deviceConfig.Capabilities.Events {
			_ = h.algorithms.Register(algorithm.NewONVIFEventDetector(adapter))
		}
	}
	return h, nil
}

// Start 启动后台事件循环与保留策略。算法默认不启动，需人工显式启用。
func (h *Hub) Start(ctx context.Context) {
	go h.eventLoop(ctx)
	record.StartRetentionLoop(ctx, h.recorder, h.safety, h.config.Record)
	go record.NewMotionRecordSupervisor(h.recorder, h.safety, h.config.Record).Run(ctx, h.Subscribe(ctx))
	_ = h.algorithms.StartAll(ctx, h.Devices(), h.events)
}

func (h *Hub) eventLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-h.events:
			h.rememberEvent(event)
			h.emit(event)
			_ = h.publisher.Publish(TopicEvents+event.DeviceID, event)
			_ = h.router.Route(ctx, event)
		}
	}
}

// Subscribe 返回一个事件订阅通道；取消 ctx 时自动注销并关闭通道。
func (h *Hub) Subscribe(ctx context.Context) <-chan model.Event {
	channel := make(chan model.Event, 32)
	h.subMu.Lock()
	h.subscribers[channel] = struct{}{}
	h.subMu.Unlock()
	go func() {
		<-ctx.Done()
		h.unsubscribe(channel)
	}()
	return channel
}

func (h *Hub) unsubscribe(channel chan model.Event) {
	h.subMu.Lock()
	defer h.subMu.Unlock()
	if _, ok := h.subscribers[channel]; ok {
		delete(h.subscribers, channel)
		close(channel)
	}
}

func (h *Hub) emit(event model.Event) {
	h.subMu.Lock()
	defer h.subMu.Unlock()
	for channel := range h.subscribers {
		select {
		case channel <- event:
		default:
			// 订阅者处理不过来时丢弃，避免阻塞事件源。
		}
	}
}

// Emit 供外部适配器注入事件（事件只产生提醒与可选录像，不驱动执行器）。
func (h *Hub) Emit(event model.Event) {
	select {
	case h.events <- event:
	default:
	}
}

// rememberEvent 把事件追加到最近事件缓冲，超过上限时丢弃最早的记录。
func (h *Hub) rememberEvent(event model.Event) {
	h.recentMu.Lock()
	defer h.recentMu.Unlock()
	h.recentEvents = append(h.recentEvents, event)
	if len(h.recentEvents) > recentEventLimit {
		// 保留最近 recentEventLimit 条；用 copy 复用底层数组，避免频繁分配。
		excess := len(h.recentEvents) - recentEventLimit
		copy(h.recentEvents, h.recentEvents[excess:])
		h.recentEvents = h.recentEvents[:recentEventLimit]
	}
}

// RecentEvents 返回最近事件快照（最新在后），供页面初始化一次性读取。
func (h *Hub) RecentEvents() []model.Event {
	h.recentMu.RLock()
	defer h.recentMu.RUnlock()
	if len(h.recentEvents) == 0 {
		return []model.Event{}
	}
	out := make([]model.Event, len(h.recentEvents))
	copy(out, h.recentEvents)
	return out
}

// Devices 返回设备列表快照。
func (h *Hub) Devices() []*model.Device {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]*model.Device, 0, len(h.devices))
	for _, device := range h.devices {
		copyValue := *device
		copyValue.AudioEnabled = h.audio.Enabled(device.ID)
		out = append(out, &copyValue)
	}
	return out
}

// Device 返回单个设备快照。
func (h *Hub) Device(id string) (*model.Device, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	device, ok := h.devices[id]
	if !ok {
		return nil, model.ErrNotFound
	}
	copyValue := *device
	copyValue.AudioEnabled = h.audio.Enabled(id)
	return &copyValue, nil
}

// RefreshStream 确保设备流已注册进 go2rtc，并刷新设备模型中的播放地址。
func (h *Hub) RefreshStream(ctx context.Context, id string) (string, error) {
	h.mu.RLock()
	adapter, ok := h.adapters[id]
	h.mu.RUnlock()
	if !ok {
		return "", model.ErrNotFound
	}
	streamURL, err := adapter.StreamURL(ctx)
	h.mu.Lock()
	if device, exists := h.devices[id]; exists {
		if err != nil {
			device.StreamReady = false
			device.StreamError = sanitizeStreamError(err)
		} else {
			device.StreamReady = true
			device.StreamError = ""
			device.StreamURL = streamURL
		}
	}
	h.mu.Unlock()
	if err != nil {
		return "", err
	}
	return streamURL, nil
}

// sanitizeStreamError 把流注册错误收敛为不含凭据的稳定文案。
// go2rtc 返回的错误可能含源地址（RTSP URL 可能带账号），必须先剥离 URL 与查询串再展示。
func sanitizeStreamError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	// 去掉任何 URL（含 userinfo/查询串），只保留错误类别描述。
	if i := strings.Index(msg, "http://"); i >= 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	if i := strings.Index(msg, "rtsp://"); i >= 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	if i := strings.Index(msg, "xiaomi://"); i >= 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	if msg == "" {
		return "流注册失败（源地址不可达或 go2rtc 未就绪）"
	}
	// 限制长度，避免把整个底层错误（可能含细节）抛给前端。
	const maxLen = 120
	if len(msg) > maxLen {
		msg = msg[:maxLen]
	}
	return msg
}

// AddDevice 添加设备（写操作需人工管理员会话）。
func (h *Hub) AddDevice(ctx context.Context, cfg model.DeviceConfig) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	if !cfg.Protocol.Valid() {
		return fmt.Errorf("不支持的协议: %s", cfg.Protocol)
	}
	cfg.ID = strings.TrimSpace(cfg.ID)
	if cfg.ID == "" {
		return fmt.Errorf("设备 id 不能为空")
	}
	h.mu.Lock()
	if _, exists := h.devices[cfg.ID]; exists {
		h.mu.Unlock()
		return fmt.Errorf("设备已存在")
	}
	h.mu.Unlock()

	adapter, err := protocol.NewAdapter(cfg, h.go2rtc.HTTP, h.go2rtc, h.transcode, h.transcodeLimiter)
	if err != nil {
		return err
	}
	// 尽力注册流；离线设备仍可保存配置，不影响摄像头本地可用性。
	// 但注册结果必须如实记录：不再静默吞错误，前端据此显示"离线/原因"而非假的"在线"。
	dev := adapter.Device()
	if _, err := adapter.StreamURL(ctx); err != nil {
		dev.StreamReady = false
		dev.StreamError = sanitizeStreamError(err)
	} else {
		dev.StreamReady = true
		dev.StreamError = ""
	}
	h.mu.Lock()
	h.devices[cfg.ID] = dev
	h.adapters[cfg.ID] = adapter
	h.configs[cfg.ID] = cfg
	h.mu.Unlock()
	h.recorder.SetPlan(model.RecordingPlan{
		DeviceID:      cfg.ID,
		Enabled:       true,
		RetentionDays: cfg.RetentionDays,
		MaxBytes:      cfg.MaxBytes,
	})
	return h.persistDevices()
}

// persistDevices 把当前内存设备配置原子化写入本地文件（0600）。
func (h *Hub) persistDevices() error {
	h.mu.RLock()
	configs := make([]model.DeviceConfig, 0, len(h.configs))
	for _, cfg := range h.configs {
		configs = append(configs, cfg)
	}
	h.mu.RUnlock()
	return h.deviceStore.save(configs)
}

// UpdateDevice 更新设备配置（写操作需人工管理员会话）。
// 未填写的字段（尤其是凭据）保留原值，避免编辑时清空已配置凭据。
func (h *Hub) UpdateDevice(ctx context.Context, id string, cfg model.DeviceConfig) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	h.mu.RLock()
	old, exists := h.configs[id]
	h.mu.RUnlock()
	if !exists {
		return model.ErrNotFound
	}
	if cfg.Name == "" {
		cfg.Name = old.Name
	}
	if cfg.Username == "" {
		cfg.Username = old.Username
	}
	if cfg.Password == "" {
		cfg.Password = old.Password
	}
	if cfg.RTSPURL == "" {
		cfg.RTSPURL = old.RTSPURL
	}
	if cfg.ONVIFEndpoint == "" {
		cfg.ONVIFEndpoint = old.ONVIFEndpoint
	}
	if cfg.ONVIFProfile == "" {
		cfg.ONVIFProfile = old.ONVIFProfile
	}
	if cfg.GB28181Channel == "" {
		cfg.GB28181Channel = old.GB28181Channel
	}
	if cfg.GB28181DeviceID == "" {
		cfg.GB28181DeviceID = old.GB28181DeviceID
	}
	if cfg.GB28181Password == "" {
		cfg.GB28181Password = old.GB28181Password
	}
	if cfg.MediaServerURL == "" {
		cfg.MediaServerURL = old.MediaServerURL
	}
	if cfg.XiaomiDeviceID == "" {
		cfg.XiaomiDeviceID = old.XiaomiDeviceID
	}
	if cfg.XiaomiModel == "" {
		cfg.XiaomiModel = old.XiaomiModel
	}
	cfg.ID = id
	if !cfg.Protocol.Valid() {
		return fmt.Errorf("不支持的协议: %s", cfg.Protocol)
	}

	// 先构造并初始化替代适配器，成功后才切换内存状态，避免更新失败时丢失原设备。
	adapter, err := protocol.NewAdapter(cfg, h.go2rtc.HTTP, h.go2rtc, h.transcode, h.transcodeLimiter)
	if err != nil {
		return err
	}
	dev := adapter.Device()
	if _, err := adapter.StreamURL(ctx); err != nil {
		dev.StreamReady = false
		dev.StreamError = sanitizeStreamError(err)
	} else {
		dev.StreamReady = true
		dev.StreamError = ""
	}

	h.mu.Lock()
	if _, exists := h.configs[id]; !exists {
		h.mu.Unlock()
		if closer, ok := adapter.(protocol.Closer); ok {
			_ = closer.Close()
		}
		return model.ErrNotFound
	}
	oldAdapter := h.adapters[id]
	h.devices[id] = dev
	h.adapters[id] = adapter
	h.configs[id] = cfg
	h.mu.Unlock()

	if closer, ok := oldAdapter.(protocol.Closer); ok {
		_ = closer.Close()
	}
	h.recorder.SetPlan(model.RecordingPlan{
		DeviceID:      cfg.ID,
		Enabled:       true,
		RetentionDays: cfg.RetentionDays,
		MaxBytes:      cfg.MaxBytes,
	})
	return h.persistDevices()
}

// DeleteDevice 删除设备（写操作需人工管理员会话）。
func (h *Hub) DeleteDevice(ctx context.Context, id string) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	adapter, exists := h.adapters[id]
	if !exists {
		h.mu.Unlock()
		return model.ErrNotFound
	}
	delete(h.devices, id)
	delete(h.adapters, id)
	delete(h.configs, id)
	h.mu.Unlock()

	// 归还适配器持有的资源（小米转码额度等），避免删除/重建设备造成泄漏。
	if closer, ok := adapter.(protocol.Closer); ok {
		_ = closer.Close()
	}

	// 清理与该设备关联的全部残留：进行中的录像、录像策略、音频状态、go2rtc 流。
	h.recorder.StopInternal(id)
	h.recorder.DeletePlan(id)
	h.audio.Drop(id)
	_ = h.go2rtc.DeleteStream(context.Background(), id)
	return h.persistDevices()
}

// SafetyStop 落实 SEC-WAF-01 一键安全停：禁用全部执行器与录像，并强制结束进行中的会话。
func (h *Hub) SafetyStop() {
	h.safety.StopAll()
	h.talk.ForceStopAll()
	h.ptz.ForceStopAll()
	h.audio.ForceOffAll()
	h.recorder.ForceStopAll()
	_ = h.publisher.Publish(TopicStatus, h.safety.Snapshot())
}

// Safety 返回安全状态机。
func (h *Hub) Safety() *control.SafetyState { return h.safety }

// PTZ 返回云台控制器。
func (h *Hub) PTZ() *control.PTZController { return h.ptz }

// Audio 返回声音控制器。
func (h *Hub) Audio() *control.AudioController { return h.audio }

// Talk 返回对讲控制器。
func (h *Hub) Talk() *control.TalkController { return h.talk }

// Recorder 返回录像管理器。
func (h *Hub) Recorder() *record.Recorder { return h.recorder }

// Algorithms 返回算法注册表。
func (h *Hub) Algorithms() *algorithm.Registry { return h.algorithms }

// SetEventRules 保存事件规则。规则只影响提醒与录像，不影响执行器。
func (h *Hub) SetEventRules(rules map[string]bool) {
	h.rulesMu.Lock()
	defer h.rulesMu.Unlock()
	h.rules = make(map[string]bool, len(rules))
	for key, value := range rules {
		h.rules[key] = value
	}
}

// EventRules 返回事件规则快照。
func (h *Hub) EventRules() map[string]bool {
	h.rulesMu.RLock()
	defer h.rulesMu.RUnlock()
	out := make(map[string]bool, len(h.rules))
	for key, value := range h.rules {
		out[key] = value
	}
	return out
}

// Settings 返回可安全展示的设置快照（不含任何凭据或原始地址）。
func (h *Hub) Settings() map[string]interface{} {
	h.mu.RLock()
	days := h.config.Record.Days
	maxGB := h.config.Record.MaxGB
	recordingPath := h.config.Record.Dir
	recordAudio := h.config.Record.Audio
	transcodeEnabled := h.config.Transcode.Enabled
	maxConcurrent := h.config.Transcode.MaxConcurrent
	algorithmConfig := h.algorithmConfig
	h.mu.RUnlock()
	return map[string]interface{}{
		"record": map[string]interface{}{
			"days":   days,
			"max_gb": maxGB,
			"audio":  recordAudio,
		},
		"recording_path": recordingPath,
		"transcode": map[string]interface{}{
			"enabled":        transcodeEnabled,
			"max_concurrent": maxConcurrent,
		},
		"safety":     h.safety.Snapshot(),
		"algorithms": h.algorithmView(algorithmConfig),
	}
}

// algorithmView 生成前端约定的算法配置视图（action 永远为 notify）。
func (h *Hub) algorithmView(cfg model.AlgorithmConfig) map[string]interface{} {
	cfg.Enabled = h.algorithms.Enabled()
	cfg = model.NormalizeAlgorithm(cfg)
	return map[string]interface{}{
		"enabled":    cfg.Enabled,
		"model":      cfg.Model,
		"confidence": cfg.Confidence,
		"action":     cfg.Action,
	}
}

// AlgorithmSettings 返回算法配置视图。
func (h *Hub) AlgorithmSettings() map[string]interface{} {
	h.mu.RLock()
	cfg := h.algorithmConfig
	h.mu.RUnlock()
	return h.algorithmView(cfg)
}

// UpdateRecordSettings 更新全局录像兜底值与录像存储位置（写操作需人工管理员会话）。
// recordingPath 变化时立即更新录像根路径并持久化，后续录像写入新目录。
func (h *Hub) UpdateRecordSettings(ctx context.Context, days, maxGB int, recordingPath string) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	if days < 0 || maxGB < 0 {
		return fmt.Errorf("保留天数与容量配额不能为负数")
	}
	recordingPath = strings.TrimSpace(recordingPath)
	if strings.HasPrefix(recordingPath, "<") {
		return fmt.Errorf("录像路径不能是占位符")
	}
	h.mu.Lock()
	if days > 0 {
		h.config.Record.Days = days
	}
	if maxGB > 0 {
		h.config.Record.MaxGB = maxGB
	}
	if recordingPath != "" {
		h.config.Record.Dir = recordingPath
	}
	dir := h.config.Record.Dir
	h.mu.Unlock()
	h.recorder.SetDir(dir)
	return h.persistSettings()
}

// UpdateAlgorithmSettings 更新算法配置（写操作需人工管理员会话）。
// action 只接受 notify，其他值（云台/对讲/发声等执行器动作）一律拒绝。
func (h *Hub) UpdateAlgorithmSettings(ctx context.Context, cfg model.AlgorithmConfig) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	if cfg.Action != "" && !model.ValidAlgorithmAction(cfg.Action) {
		return fmt.Errorf("事件动作仅允许 notify（仅提醒），拒绝执行器动作")
	}
	cfg = model.NormalizeAlgorithm(cfg)
	if err := h.algorithms.SetEnabled(ctx, cfg.Enabled); err != nil {
		return err
	}
	h.mu.Lock()
	h.algorithmConfig = cfg
	h.mu.Unlock()
	return h.persistSettings()
}

// persistSettings 把可写设置原子化写入本地文件（0600）。
func (h *Hub) persistSettings() error {
	h.mu.RLock()
	value := runtimeSettings{
		RecordingPath: h.config.Record.Dir,
		Algorithms:    h.algorithmConfig,
	}
	value.Record.Days = h.config.Record.Days
	value.Record.MaxGB = h.config.Record.MaxGB
	h.mu.RUnlock()
	return h.settingsStore.save(value)
}

// RecordDir 返回录像根路径（部署层挂载 NAS 后的本地目录）。
func (h *Hub) RecordDir() string { return h.config.Record.Dir }

// RecordMaxGB 返回全局录像容量配额（GB），仅作未配置设备计划的兜底。
func (h *Hub) RecordMaxGB() int { return h.config.Record.MaxGB }

// TranscodeUsed 返回当前占用转码额度，供状态展示。
func (h *Hub) TranscodeUsed() int { return h.transcodeLimiter.Used() }

// Close 释放资源。
func (h *Hub) Close() error {
	h.algorithms.CloseAll()
	h.recorder.ForceStopAll()
	h.mu.RLock()
	adapters := make([]protocol.Adapter, 0, len(h.adapters))
	for _, adapter := range h.adapters {
		adapters = append(adapters, adapter)
	}
	h.mu.RUnlock()
	for _, adapter := range adapters {
		if closer, ok := adapter.(protocol.Closer); ok {
			_ = closer.Close()
		}
	}
	return h.publisher.Close()
}
