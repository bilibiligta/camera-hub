package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/algorithm"
	"camera-hub/internal/control"
	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	"camera-hub/internal/record"
)

// recentEventLimit 是最近事件缓冲上限，避免长时间运行内存无限增长。
const recentEventLimit = 200

// Hub 组装所有子系统，是 REST 层与底层协议/控制/录像/算法之间的唯一中介。
type Hub struct {
	warmMu     sync.Mutex
	warm       map[string]*warmJob
	config     *model.Config
	editMu     sync.RWMutex
	settingsMu sync.Mutex
	detectorMu sync.Mutex
	runCtx     context.Context
	cancel     context.CancelFunc
	gbPlatform protocol.GBPlatform
	gbPreview  media.Pool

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
	xiaomiPTZ   *XiaomiPTZProxy
	ptz         *control.PTZController
	audio       *control.AudioController
	talk        *control.TalkController
	recorder    *record.Recorder
	algorithms  *algorithm.Registry
	router      *algorithm.EventRouter
	publisher   Publisher
	go2rtc      *protocol.Go2RTCClient
	deviceHTTP  *http.Client

	transcode        model.TranscodeConfig
	transcodeLimiter *protocol.TranscodeLimiter

	events      chan model.Event
	subMu       sync.Mutex
	subscribers map[chan model.Event]struct{}

	// recentEvents 是最近事件的环形缓冲，供 /api/v1/events/list 一次性快照读取，
	// 与 SSE 长连接 /api/v1/events 分工：列表用于页面初始化，SSE 用于增量推送。
	recentMu     sync.RWMutex
	recentEvents []model.Event
	history      *eventHistory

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
	go2rtc := &protocol.Go2RTCClient{BaseURL: cfg.Go2RTC.APIURL, HTTP: client, MemoryOnly: true}
	if !cfg.Go2RTC.Enabled {
		go2rtc.BaseURL = ""
	}

	// 运行期设置覆盖配置文件：录像路径、兜底配额、算法配置。
	var rules map[string]bool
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
		rules = stored.Rules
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
		config:          cfg,
		devices:         make(map[string]*model.Device),
		adapters:        make(map[string]protocol.Adapter),
		configs:         make(map[string]model.DeviceConfig),
		deviceStore:     deviceStore,
		settingsStore:   settingsStore,
		algorithmConfig: cfg.Algorithms,
		safety:          control.NewSafetyState(),
		controlLock:     &control.ControlLock{},
		publisher:       publisher,
		go2rtc:          go2rtc,
		deviceHTTP:      client,
		transcode:       cfg.Transcode,
		events:          make(chan model.Event, 64),
		subscribers:     make(map[chan model.Event]struct{}),
		recentEvents:    make([]model.Event, 0, recentEventLimit),
		rules:           make(map[string]bool),
	}
	if cfg.Transcode.Enabled {
		h.transcodeLimiter = protocol.NewTranscodeLimiter(cfg.Transcode.MaxConcurrent)
	}
	h.xiaomiPTZ = NewXiaomiPTZProxy(go2rtc, h.safety, cfg.Safety)
	h.xiaomiPTZ.control = h.controlLock
	h.xiaomiPTZ.lookup = h.lookup
	h.ptz = control.NewPTZController(h.adapters, h.safety, cfg.Safety, h.controlLock)
	h.audio = control.NewAudioController(h.adapters, h.safety)
	h.talk = control.NewTalkController(h.adapters, h.safety, cfg.Safety, h.controlLock)
	h.recorder = record.NewRecorder(h.adapters, h.safety, cfg.Record)
	h.talk.SetLookup(h.lookup)
	h.ptz.SetLookup(h.lookup)
	h.audio.SetLookup(h.lookup)
	h.recorder.SetLookup(h.lookup)
	h.recorder.SetSubSource(h.recordSubSource)
	h.recorder.SetRelay(h.go2rtc)
	h.SetEventRules(rules)
	h.algorithms = algorithm.NewRegistry(h.safety)
	h.algorithms.SetEnabledInternal(cfg.Algorithms.Enabled)
	h.router = algorithm.NewEventRouter(&mqttReminderSink{publisher: publisher})

	for _, deviceConfig := range cfg.Devices {
		if err := deviceConfig.NormalizeTalkProtocol(); err != nil {
			return nil, err
		}
		adapter, err := protocol.NewAdapter(deviceConfig, client, go2rtc, h.transcode, h.transcodeLimiter)
		if err != nil {
			return nil, err
		}
		if !validDeviceID.MatchString(deviceConfig.ID) || h.devices[deviceConfig.ID] != nil {
			return nil, fmt.Errorf("设备标识无效或重复")
		}
		view := h.deviceView(adapter, deviceConfig)
		view.PreviewMode, view.PreviewBitrate, view.XiaomiSubtype, view.ONVIFVideo = deviceConfig.PreviewMode, deviceConfig.PreviewBitrate, deviceConfig.XiaomiSubtype, deviceConfig.ONVIFVideo
		h.devices[deviceConfig.ID] = &view
		h.adapters[deviceConfig.ID] = adapter
		h.configs[deviceConfig.ID] = deviceConfig
		h.recorder.SetPlan(model.RecordingPlan{
			DeviceID:      deviceConfig.ID,
			Enabled:       true,
			RetentionDays: deviceConfig.RetentionDays,
			MaxBytes:      deviceConfig.MaxBytes,
		})
	}
	if err := h.recorder.LoadPlans(cfg.SettingsFile); err != nil {
		return nil, err
	}
	return h, nil
}

// Start 启动后台事件循环与保留策略。算法默认不启动，需人工显式启用。
func (h *Hub) Start(ctx context.Context) {
	h.detectorMu.Lock()
	if h.runCtx != nil {
		h.detectorMu.Unlock()
		return
	}
	h.runCtx, h.cancel = context.WithCancel(ctx)
	ctx = h.runCtx
	h.detectorMu.Unlock()
	h.restoreHistory(ctx)
	go h.eventLoop(ctx)
	go h.watchEventCoverage(ctx)
	recordConfig := h.recorder.Config()
	record.StartRetentionLoop(ctx, h.recorder, h.safety, recordConfig)
	go record.NewMotionRecordSupervisor(h.recorder, h.safety, recordConfig).Run(ctx, h.recordEvents(ctx))
	h.syncAlgorithms()
	// 只为确有需要的适配器注册和预热，按需模式不在冷启动时取流。
	go func() {
		for _, dev := range h.Devices() {
			if ctx.Err() != nil {
				return
			}
			if dev.Enabled && !dev.StreamReady && dev.Protocol != model.ProtocolGB28181 {
				if _, err := h.RefreshStream(ctx, dev.ID); err == nil {
					h.editMu.RLock()
					h.keepWarm(dev.ID, false)
					h.editMu.RUnlock()
				}
			}
		}
	}()
}

// 只检查本机订阅代次，不发探测请求，也不因一段时间无告警而启动分析。
func (h *Hub) watchEventCoverage(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if h.algorithms.RefreshCoverage() {
				h.syncAlgorithms()
			}
		}
	}
}

func (h *Hub) eventLoop(ctx context.Context) {
	// Filter repeat device notifications before fan-out, preserving distinct channels.
	recent := make(map[model.EventKey]time.Time)
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-h.events:
			if event.Timestamp.IsZero() {
				event.Timestamp = time.Now().UTC()
			}
			if event.Type == model.EventBabyCry {
				if event.Data == nil {
					event.Data = map[string]any{}
				}
				if event.Data["detector"] == "local-cry" {
					event.Data["source"] = "local-model"
				}
			}
			switch event.Type {
			case model.EventMotion, model.EventSound, model.EventHuman, model.EventAreaIntrusion, model.EventLineCross,
				model.EventLoiter, model.EventVideoTamper, model.EventFaceRecognized, model.EventBabyFaceCovered:
				if event.Data == nil {
					h.mu.RLock()
					if cfg, ok := h.configs[event.DeviceID]; ok && cfg.Protocol == model.ProtocolONVIF {
						event.Data = map[string]any{"source": "onvif"}
					}
					h.mu.RUnlock()
				}
				k := event.Key()
				now := time.Now()
				if now.Sub(recent[k]) < 3*time.Second {
					continue
				}
				if len(recent) >= 4096 {
					clear(recent)
				}
				recent[k] = now
			}
			h.rememberEvent(event)
			h.captureEventImage(ctx, event)
			h.emit(event)
			if h.safety.AutomationEnabled() && h.eventRuleEnabled(event) {
				_ = h.publisher.Publish(TopicEvents+event.DeviceID, event)
				_ = h.router.Route(ctx, event)
			}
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
	stale, _ := event.Data["gb_stale"].(bool)
	var gb *protocol.GB28181Adapter
	// SIP 告警同时包含注册设备与通道。只把明确匹配的通道映射到已配置的别名。
	if event.Type == model.EventGB28181Alarm {
		channel, _ := event.Data["channel_id"].(string)
		h.mu.RLock()
		var matches []string
		for id, cfg := range h.configs {
			if cfg.Protocol != model.ProtocolGB28181 || cfg.MediaServerURL != "" || !cfg.Enabled {
				continue
			}
			parent := cfg.GB28181DeviceID
			if channel != "" {
				if cfg.GB28181Channel != channel || (parent != "" && event.DeviceID != "" && parent != event.DeviceID && event.DeviceID != channel) {
					continue
				}
			} else if event.DeviceID == "" || (parent != event.DeviceID && cfg.GB28181Channel != event.DeviceID) {
				continue
			}
			matches = append(matches, id)
		}
		identified := len(matches) == 1
		if identified && channel != "" {
			gb, _ = h.adapters[matches[0]].(*protocol.GB28181Adapter)
		}
		// 某些设备在告警 XML 中发送父设备编号和未登记的通道编号。
		// 只有同一父设备下恰好一个已配置通道时才回退映射，避免多通道误归属。
		if len(matches) == 0 && event.DeviceID != "" {
			for id, cfg := range h.configs {
				if cfg.Protocol != model.ProtocolGB28181 || cfg.MediaServerURL != "" || !cfg.Enabled {
					continue
				}
				if cfg.GB28181DeviceID == event.DeviceID || cfg.GB28181Channel == event.DeviceID {
					matches = append(matches, id)
				}
			}
		}
		h.mu.RUnlock()
		// 只接受国标解析器识别的具体类别。单设备兜底映射仍保留通用告警。
		kind, _ := event.Data["native_type"].(string)
		event = eventMetadata(event)
		event.Data["source"] = "gb28181"
		if identified {
			switch model.EventType(kind) {
			case model.EventMotion, model.EventLineCross, model.EventAreaIntrusion, model.EventLoiter, model.EventVideoTamper:
				event.Type = model.EventType(kind)
			}
		}
		// 设备级告警无通道时，不把它误归到多通道录像机的任意一路。
		if len(matches) == 1 {
			event.DeviceID = matches[0]
		}
	}
	select {
	case h.events <- event:
		if !stale && gb != nil && event.Type == model.EventMotion && h.algorithms != nil {
			h.algorithms.ObserveGBMotion(event.DeviceID, gb, event.Timestamp)
		}
	default:
	}
}

// rememberEvent 把事件追加到最近事件缓冲，超过上限时丢弃最早的记录。
func (h *Hub) rememberEvent(event model.Event) {
	if store := h.historyStore(); store != nil {
		if err := store.append(event); err != nil {
			recordDiagnostic("events", "error", "历史事件写入失败，保留本次实时提醒。请检查本机存储空间和权限。")
		}
	}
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
		copyValue := h.snapshotLocked(device)
		out = append(out, &copyValue)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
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
	copyValue := h.snapshotLocked(device)
	return &copyValue, nil
}

func (h *Hub) snapshotLocked(d *model.Device) model.Device {
	view := *d
	view.AudioEnabled = h.audio.Enabled(d.ID)
	if provider, ok := h.adapters[d.ID].(interface{ MediaStats() (int, int, bool) }); ok {
		view.MediaInputs, view.MediaReaders, view.StreamReady = provider.MediaStats()
	}
	return view
}

// RefreshStream 刷新平台播放入口，按需取流的原生设备只在协商后标记为已连接。
func (h *Hub) RefreshStream(ctx context.Context, id string) (string, error) {
	h.editMu.RLock()
	defer h.editMu.RUnlock()
	return h.refreshStream(ctx, id, false)
}

func (h *Hub) refreshStream(ctx context.Context, id string, preview bool) (string, error) {
	adapter := h.lookup(id)
	if adapter == nil {
		return "", model.ErrNotFound
	}
	register := adapter.StreamURL
	if raw, ok := adapter.(interface {
		RawStreamURL(context.Context) (string, error)
	}); ok && !preview {
		register = raw.RawStreamURL
	}
	streamURL, err := register(ctx)
	h.mu.Lock()
	if device, exists := h.devices[id]; exists && h.adapters[id] == adapter {
		if err != nil {
			device.StreamURL = ""
			device.StreamReady = false
			device.StreamError = sanitizeStreamError(err)
		} else {
			_, native := adapter.(protocol.NativeProvider)
			device.StreamReady = !native
			device.StreamError = ""
			device.StreamURL = streamURL
		}
	}
	h.mu.Unlock()
	if err != nil {
		return "", fmt.Errorf("%s", sanitizeStreamError(err))
	}
	return streamURL, nil
}

// sanitizeStreamError 把流注册错误收敛为不含凭据的稳定文案。
// go2rtc 返回的错误可能含源地址（RTSP URL 可能带账号），必须先剥离 URL 与查询串再展示。
func sanitizeStreamError(err error) string {
	if err == nil {
		return ""
	}
	return "无法注册视频流，请检查相机地址、认证和媒体服务"
}

var validDeviceID = regexp.MustCompile("^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,95}$")

func (h *Hub) lookup(id string) protocol.Adapter {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if d := h.devices[id]; d != nil && d.Enabled {
		return h.adapters[id]
	}
	return nil
}

// 先保存完整的新配置快照，磁盘写入失败时当前设备和媒体会话保持原状。
func (h *Hub) saveChange(id string, replacement *model.DeviceConfig) error {
	h.mu.RLock()
	configs := make([]model.DeviceConfig, 0, len(h.configs)+1)
	for key, c := range h.configs {
		if key != id {
			configs = append(configs, c)
		}
	}
	h.mu.RUnlock()
	if replacement != nil {
		configs = append(configs, *replacement)
	}
	sort.Slice(configs, func(i, j int) bool { return configs[i].ID < configs[j].ID })
	return h.deviceStore.save(configs)
}

func (h *Hub) replaceDevice(ctx context.Context, cfg model.DeviceConfig) error {
	if err := cfg.NormalizeTalkProtocol(); err != nil {
		return err
	}
	adapter, err := protocol.NewAdapter(cfg, h.deviceHTTP, h.go2rtc, h.transcode, h.transcodeLimiter)
	if err != nil {
		return err
	}
	if err = h.saveChange(cfg.ID, &cfg); err != nil {
		return err
	}
	h.detach(cfg.ID)
	view := h.deviceView(adapter, cfg)
	view.PreviewMode, view.PreviewBitrate, view.XiaomiSubtype, view.ONVIFVideo = cfg.PreviewMode, cfg.PreviewBitrate, cfg.XiaomiSubtype, cfg.ONVIFVideo
	h.mu.Lock()
	if gb, ok := adapter.(*protocol.GB28181Adapter); ok {
		gb.SetPlatform(h.gbPlatform)
	}
	h.devices[cfg.ID] = &view
	h.adapters[cfg.ID] = adapter
	h.configs[cfg.ID] = cfg
	h.mu.Unlock()
	if _, ok := h.recorder.Plan(cfg.ID); !ok {
		h.recorder.SetPlan(model.RecordingPlan{DeviceID: cfg.ID, Enabled: true, RetentionDays: cfg.RetentionDays, MaxBytes: cfg.MaxBytes})
	}
	if cfg.Enabled && (cfg.Protocol != model.ProtocolGB28181 || cfg.MediaServerURL != "") {
		if _, err := h.refreshStream(ctx, cfg.ID, false); err == nil {
			h.keepWarm(cfg.ID, false)
		}
	}
	h.syncAlgorithms()
	return nil
}

func (h *Hub) detach(id string) {
	h.endWarm(id)
	h.mu.RLock()
	a := h.adapters[id]
	hadSub := h.configs[id].SubStreamURL != ""
	hadPreview := h.configs[id].TranscodeH264 && h.configs[id].Protocol != model.ProtocolXiaomi && h.configs[id].Protocol != model.ProtocolONVIF
	h.mu.RUnlock()
	if a == nil {
		return
	}
	h.mu.Lock()
	delete(h.adapters, id)
	delete(h.devices, id)
	delete(h.configs, id)
	h.mu.Unlock()
	h.ptz.CancelDevice(id)
	h.talk.CancelDevice(id)
	if h.xiaomiPTZ != nil {
		h.xiaomiPTZ.cancelDevice(id)
	}
	h.syncAlgorithms()
	h.recorder.StopInternal(id)
	h.audio.Drop(id)
	if closer, ok := a.(protocol.Closer); ok {
		_ = closer.Close()
	}
	if _, native := a.(protocol.NativeProvider); native || h.go2rtc == nil {
		return
	}
	_ = h.go2rtc.DeleteStream(context.Background(), id)
	if hadPreview {
		h.transcodeLimiter.DropPreview(id)
		_ = h.go2rtc.DeleteStream(context.Background(), ".camera-hub-h264-"+id)
	}
	if hadSub {
		_ = h.go2rtc.DeleteStream(context.Background(), subStreamName(id))
	}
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
	if !validDeviceID.MatchString(cfg.ID) {
		return fmt.Errorf("%w: 设备标识不合法", model.ErrUnsupported)
	}
	h.editMu.Lock()
	defer h.editMu.Unlock()
	h.mu.RLock()
	_, exists := h.devices[cfg.ID]
	h.mu.RUnlock()
	if exists {
		return model.ErrConflict
	}
	if cfg.XMChannel < 0 {
		cfg.XMChannel = 0
	}
	return h.replaceDevice(ctx, cfg)
}

// UpdateDevice 更新设备配置（写操作需人工管理员会话）。
// 未填写的字段（尤其是凭据）保留原值，避免编辑时清空已配置凭据。
func (h *Hub) UpdateDevice(ctx context.Context, id string, cfg model.DeviceConfig) error {
	return h.updateDevice(ctx, id, cfg, true)
}

// 旧版客户端没有独立预览选项，编辑时必须区分省略与显式关闭。
func (h *Hub) updateDevice(ctx context.Context, id string, cfg model.DeviceConfig, hasLowPreview bool) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	h.editMu.Lock()
	defer h.editMu.Unlock()
	h.mu.RLock()
	old, exists := h.configs[id]
	h.mu.RUnlock()
	if !exists {
		return model.ErrNotFound
	}
	if cfg.Protocol != old.Protocol {
		return fmt.Errorf("%w: 请以新设备添加不同协议", model.ErrUnsupported)
	}
	if cfg.TalkProtocol == "" {
		cfg.TalkProtocol = old.TalkProtocol
	}
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays = old.RetentionDays
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = old.MaxBytes
	}
	if cfg.MediaServerPlayPath == "" {
		cfg.MediaServerPlayPath = old.MediaServerPlayPath
	}
	if cfg.StreamURL == "" {
		cfg.StreamURL = old.StreamURL
	}
	if cfg.SubStreamURL == "" {
		cfg.SubStreamURL = old.SubStreamURL
	}
	if cfg.Name == "" {
		cfg.Name = old.Name
	}
	if cfg.XMEndpoint == "" {
		cfg.XMEndpoint = old.XMEndpoint
	}
	if cfg.XMChannel < 0 {
		cfg.XMChannel = old.XMChannel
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
	if cfg.XiaomiSubtype == "" {
		cfg.XiaomiSubtype = old.XiaomiSubtype
	}
	if cfg.PreviewMode == "" {
		cfg.PreviewMode = old.PreviewMode
	}
	if cfg.PreviewBitrate == "" {
		cfg.PreviewBitrate = old.PreviewBitrate
	}
	if cfg.ONVIFVideo == "" {
		cfg.ONVIFVideo = old.ONVIFVideo
	}
	if cfg.ONVIFEndpoint == "" {
		cfg.ONVIFEndpoint = old.ONVIFEndpoint
	}
	if cfg.ONVIFProfile == "" {
		cfg.ONVIFProfile = old.ONVIFProfile
	}
	if !hasLowPreview {
		cfg.ONVIFLowPreview = old.ONVIFLowPreview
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

	return h.replaceDevice(ctx, cfg)
}

func (h *Hub) DeleteDevice(ctx context.Context, id string) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	h.editMu.Lock()
	defer h.editMu.Unlock()
	h.mu.RLock()
	_, exists := h.configs[id]
	h.mu.RUnlock()
	if !exists {
		return model.ErrNotFound
	}
	if err := h.saveChange(id, nil); err != nil {
		return err
	}
	h.detach(id)
	h.syncAlgorithms()
	return h.recorder.DeletePlan(id)
}

// SafetyStop 落实 SEC-WAF-01 一键安全停：禁用全部执行器与录像，并强制结束进行中的会话。
func (h *Hub) SafetyStop() {
	h.safety.StopAll()
	if h.xiaomiPTZ != nil {
		h.xiaomiPTZ.ForceStopAll()
	}
	h.talk.ForceStopAll()
	h.ptz.ForceStopAll()
	h.audio.ForceOffAll()
	h.syncAlgorithms()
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
	subscriptions := make(map[string]string)
	failures := make(map[string]string)
	topics := make(map[string][]model.EventType)
	h.mu.RLock()
	for id, adapter := range h.adapters {
		if gb, ok := adapter.(*protocol.GB28181Adapter); ok {
			phase, detail := gb.AlarmSubscription()
			subscriptions[id] = phase
			if detail != "" {
				failures[id] = detail
			}
			continue
		}
		if provider, ok := adapter.(interface{ EventFailure() string }); ok {
			if stage := provider.EventFailure(); stage != "" {
				failures[id] = stage
			}
		}
		if provider, ok := adapter.(interface{ EventTopics() []model.EventType }); ok {
			if kinds := provider.EventTopics(); len(kinds) > 0 {
				topics[id] = kinds
			}
		}
		if status, ok := adapter.(interface{ EventStatus() string }); ok {
			subscriptions[id] = status.EventStatus()
		}
	}
	h.mu.RUnlock()
	cfg.Enabled = h.algorithms.Enabled()
	cfg = model.NormalizeAlgorithm(cfg)
	native, local := h.algorithms.Coverage()
	vision, cry := algorithm.VisionAvailable(context.Background()), algorithm.CryAvailable()
	return map[string]interface{}{
		"revision":            algorithmRevision(cfg),
		"runtime":             h.analysisStates(cfg, nil, native, local, vision, cry),
		"ai_startup":          aiStartup(),
		"enabled":             cfg.Enabled,
		"model":               cfg.Model,
		"confidence":          cfg.Confidence,
		"scheduled":           h.algorithms.Scheduled(),
		"subscriptions":       subscriptions,
		"subscription_errors": failures,
		"subscription_epochs": h.algorithms.NativeEpochs(),
		"event_topics":        topics,
		"native_observed":     native,
		"local_scheduled":     local,
		"vision_available":    vision,
		"vision_configured":   os.Getenv("CAMERA_HUB_VISION_SOCKET") != "",
		"targets":             cfg.Targets,
		"paused":              cfg.Paused,
		"devices":             cfg.Devices, "cry_available": cry,
		"action": cfg.Action,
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
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	next := h.settingsSnapshot()
	if days > 0 {
		next.Record.Days = days
	}
	if maxGB > 0 {
		next.Record.MaxGB = maxGB
	}
	if recordingPath != "" {
		next.RecordingPath = recordingPath
	}
	if err := h.settingsStore.save(next); err != nil {
		return fmt.Errorf("无法保存录像设置，请检查配置目录权限和可用空间")
	}
	h.mu.Lock()
	h.config.Record.Days = next.Record.Days
	h.config.Record.MaxGB = next.Record.MaxGB
	h.config.Record.Dir = next.RecordingPath
	h.mu.Unlock()
	h.recorder.UpdateSettings(next.RecordingPath, next.Record.Days, next.Record.MaxGB)
	return nil
}

// normalizeTargets 由每台设备的选择生成旧界面可读的摘要。调度只使用原分配，
// 避免用设备集合和模型集合的笛卡尔积放大解码负载。
func (h *Hub) normalizeTargets(cfg *model.AlgorithmConfig) error {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var devices, models []string
	targets := make(map[string][]string, len(cfg.Targets))
	for id, names := range cfg.Targets {
		d := h.devices[id]
		if d == nil || !validDeviceID.MatchString(id) || !d.Enabled || len(names) == 0 {
			return fmt.Errorf("%w: 请选择已启用的设备和对应的检测项", model.ErrUnsupported)
		}
		for _, name := range names {
			if !model.SupportedAlgorithmModel(name) || (model.RequiresAudio(name) && !d.Capabilities.Audio) {
				return fmt.Errorf("%w: 检测项不受支持或设备未启用音频", model.ErrUnsupported)
			}
			if !slices.Contains(targets[id], name) {
				targets[id] = append(targets[id], name)
			}
			if !slices.Contains(models, name) {
				models = append(models, name)
			}
		}
		devices = append(devices, id)
	}
	slices.Sort(devices)
	slices.Sort(models)
	cfg.Targets = targets
	cfg.Devices, cfg.Model = strings.Join(devices, ","), strings.Join(models, ",")
	return nil
}

// UpdateAlgorithmSettings 更新算法配置（写操作需人工管理员会话）。
// action 只接受 notify，其他值（云台/对讲/发声等执行器动作）一律拒绝。
func (h *Hub) UpdateAlgorithmSettings(ctx context.Context, cfg model.AlgorithmConfig) error {
	return h.updateAlgorithmSettings(ctx, cfg, "")
}

var errAlgorithmConflict = fmt.Errorf("平台分析已在其他页面或 HA 修改，请核对最新选择")

func (h *Hub) updateAlgorithmSettings(ctx context.Context, cfg model.AlgorithmConfig, revision string) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	if cfg.Action != "" && !model.ValidAlgorithmAction(cfg.Action) {
		return fmt.Errorf("事件动作仅允许 notify（仅提醒），拒绝执行器动作")
	}
	if cfg.Targets != nil {
		if cfg.Enabled && len(cfg.Targets) == 0 && (cfg.Model != "" || cfg.Devices != "") {
			return fmt.Errorf("%w: 空选择不能同时指定全局检测范围", model.ErrUnsupported)
		}
		if err := h.normalizeTargets(&cfg); err != nil {
			return err
		}
	}
	cfg = model.NormalizeAlgorithm(cfg)
	models := model.AlgorithmModels(cfg)
	if cfg.Enabled && cfg.Targets == nil && len(models) == 0 {
		return fmt.Errorf("%w: 请选择支持的本地检测方式", model.ErrUnsupported)
	}
	for _, name := range models {
		if !model.SupportedAlgorithmModel(name) {
			return fmt.Errorf("%w: 请选择支持的本地检测方式", model.ErrUnsupported)
		}
	}
	cfg.Model = strings.Join(models, ",")
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	next := h.settingsSnapshot()
	if revision != "" && revision != algorithmRevision(next.Algorithms) {
		return errAlgorithmConflict
	}
	// A missing worker must not prevent removal of another algorithm.
	added := func(name string) bool {
		if cfg.Targets == nil {
			return true
		}
		for id, names := range cfg.Targets {
			if slices.Contains(names, name) && !slices.Contains(next.Algorithms.Targets[id], name) {
				return true
			}
		}
		return false
	}
	if cfg.Enabled {
		var available map[string]bool
		for _, name := range models {
			if !added(name) || name == "local-motion" || model.RequiresAudio(name) {
				continue
			}
			if cfg.Targets == nil {
				return fmt.Errorf("%w: 视觉模型需要逐台指定分析设备", model.ErrUnsupported)
			}
			// HOG is built into the vision service. A busy or starting worker
			// must not make the built-in detector look like a missing model file.
			if name == "local-human" {
				if os.Getenv("CAMERA_HUB_VISION_SOCKET") == "" {
					return fmt.Errorf("%w: 请先启用平台视觉服务并重启，人形侦测无需下载模型", model.ErrUnsupported)
				}
				continue
			}
			if available == nil {
				available = algorithm.VisionAvailable(ctx)
			}
			if !available[name] {
				if name == "local-face" {
					return fmt.Errorf("%w: 人脸识别未就绪，请检查视觉服务、YuNet、SFace 和人脸登记样本", model.ErrUnsupported)
				}
				return fmt.Errorf("%w: 婴儿面部遮挡未就绪，请检查视觉服务和专用模型", model.ErrUnsupported)
			}
		}
	}
	if cfg.Targets == nil && next.Algorithms.Targets != nil {
		if cfg.Enabled {
			return fmt.Errorf("%w: 已按设备设置补充分析，请刷新页面后重新保存", model.ErrUnsupported)
		}
		cfg = next.Algorithms
		cfg.Enabled = false
	}
	if cfg.Enabled && added("local-cry") && slices.Contains(models, "local-cry") && (cfg.Devices == "" || !algorithm.CryAvailable()) {
		return fmt.Errorf("%w: 请先启动本地哭声服务并选择设备", model.ErrUnsupported)
	}
	if cfg.Enabled && cfg.Targets == nil && cfg.Devices != "" {
		seen := map[string]bool{}
		h.mu.RLock()
		for _, id := range strings.Split(cfg.Devices, ",") {
			device, ok := h.configs[id]
			if id == "" || seen[id] || !ok || !device.Enabled || (slices.ContainsFunc(models, model.RequiresAudio) && !device.Capabilities.Audio) {
				h.mu.RUnlock()
				return fmt.Errorf("%w: 请仅选择已启用且符合能力要求的设备", model.ErrUnsupported)
			}
			seen[id] = true
		}
		h.mu.RUnlock()
	}
	cfg.Paused = next.Algorithms.Paused
	next.Algorithms = cfg
	if err := h.settingsStore.save(next); err != nil {
		return fmt.Errorf("无法保存检测设置，请检查配置目录权限和可用空间")
	}
	h.algorithms.SetEnabledInternal(cfg.Enabled)
	h.mu.Lock()
	h.algorithmConfig = cfg
	h.mu.Unlock()
	h.syncAlgorithms()
	return nil
}

// 所有设置写操作由 settingsMu 串行化。先写入完整快照，成功后才发布到运行中的组件。
func (h *Hub) updateEventRules(ctx context.Context, rules map[string]bool, automation *bool) error {
	if _, err := control.RequireHumanSession(ctx); err != nil {
		return err
	}
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	if h.safety.Snapshot().SafetyStopped {
		return model.ErrDisabled
	}
	if automation != nil && !*automation {
		return model.ErrUnsupported
	}
	if rules != nil {
		next := h.settingsSnapshot()
		next.Rules = rules
		if err := h.settingsStore.save(next); err != nil {
			return fmt.Errorf("无法保存事件规则，请检查配置目录权限和可用空间")
		}
		h.SetEventRules(rules)
	}
	if automation != nil {
		if err := h.safety.SetAutomation(ctx, *automation); err != nil {
			return err
		}
		h.syncAlgorithms()
		h.recorder.RefreshBuffers()
	}
	return nil
}

func (h *Hub) settingsSnapshot() runtimeSettings {
	h.mu.RLock()
	value := runtimeSettings{
		RecordingPath: h.config.Record.Dir,
		Algorithms:    h.algorithmConfig,
		Rules:         h.EventRules(),
	}
	value.Record.Days = h.config.Record.Days
	value.Record.MaxGB = h.config.Record.MaxGB
	h.mu.RUnlock()
	return value
}

// RecordDir 返回录像根路径（部署层挂载 NAS 后的本地目录）。
func (h *Hub) RecordDir() string { h.mu.RLock(); defer h.mu.RUnlock(); return h.config.Record.Dir }

// RecordMaxGB 返回全局录像容量配额（GB），仅作未配置设备计划的兜底。
func (h *Hub) RecordMaxGB() int { h.mu.RLock(); defer h.mu.RUnlock(); return h.config.Record.MaxGB }

// TranscodeUsed 返回当前占用转码额度，供状态展示。
func (h *Hub) TranscodeUsed() int { return h.transcodeLimiter.Used() }

// Close 释放资源。
func (h *Hub) Close() error {
	h.editMu.Lock()
	defer h.editMu.Unlock()
	h.detectorMu.Lock()
	if h.cancel != nil {
		h.cancel()
	}
	h.endWarm("")
	h.algorithms.CloseAll()
	if h.xiaomiPTZ != nil {
		h.xiaomiPTZ.ForceStopAll()
	}
	h.detectorMu.Unlock()
	h.talk.ForceStopAll()
	h.ptz.ForceStopAll()
	h.recorder.ForceStopAll()
	if store := h.historyStore(); store != nil {
		store.close()
	}
	h.gbPreview.Close()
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

func (h *Hub) ruleEnabled(t model.EventType) bool {
	h.rulesMu.RLock()
	defer h.rulesMu.RUnlock()
	enabled, exists := h.rules[string(t)]
	return !exists || enabled
}

// 告警页面仍可查看所有事件，规则独立决定是否通知和触发录像。
// 分类后的国标事件同时受国标总开关、具体事件规则和原有提醒录像授权约束。
func (h *Hub) eventRuleEnabled(e model.Event) bool {
	return h.ruleEnabled(e.Type) && (e.Data["source"] != "gb28181" || h.ruleEnabled(model.EventGB28181Alarm))
}

func (h *Hub) recordEvents(ctx context.Context) <-chan model.Event {
	in := h.Subscribe(ctx)
	out := make(chan model.Event, 32)
	go func() {
		defer close(out)
		for e := range in {
			if !h.eventRuleEnabled(e) {
				continue
			}
			gate := e.Type
			if e.Data["source"] == "gb28181" {
				gate = model.EventGB28181Alarm
			}
			if gate.IsReminderOnly() {
				plan, ok := h.recorder.Plan(e.DeviceID)
				if !ok || !plan.AllowsEventRecording(gate) {
					continue
				}
			}
			select {
			case out <- e:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func (h *Hub) syncAlgorithms() {
	h.detectorMu.Lock()
	defer h.detectorMu.Unlock()
	if h.runCtx == nil || h.runCtx.Err() != nil {
		return
	}
	h.mu.RLock()
	cfg := h.algorithmConfig
	inputs := make(map[string]algorithm.Input)
	for id, dev := range h.devices {
		if !dev.Enabled {
			continue
		}
		d := *dev
		in := algorithm.Input{Device: &d, Adapter: h.adapters[id]}
		if _, native := in.Adapter.(protocol.NativeProvider); !native && h.go2rtc != nil {
			in.Relay = h.go2rtc
		}
		inputs[id] = in
	}
	h.mu.RUnlock()
	h.algorithms.Sync(h.runCtx, inputs, cfg, h.events)
}
