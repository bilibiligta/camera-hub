// Package model 定义 camera-hub 全平台共享的统一数据模型。
// 隐私铁律：本包只承载结构与类型，不含任何地址、账号、令牌、密码或真实设备 ID。
package model

import (
	"sync/atomic"
	"time"
)

// Protocol 表示摄像头接入协议。
type Protocol string

const (
	ProtocolRTSP    Protocol = "rtsp"
	ProtocolONVIF   Protocol = "onvif"
	ProtocolGB28181 Protocol = "gb28181"
	ProtocolXiaomi  Protocol = "xiaomi"
	ProtocolXM      Protocol = "xm"
)

// 协议包启动时绑定只读查询，以同一份工厂注册表校验 YAML、设备写入和算法调度。
var extensionLookup atomic.Pointer[func(Protocol) bool]

func BindProtocolLookup(lookup func(Protocol) bool) {
	if lookup == nil || !extensionLookup.CompareAndSwap(nil, &lookup) {
		panic("协议注册表只能绑定一次")
	}
}

// SupportsEventSubscription 表示设备适配器可提供独立告警订阅，国标由 SIP 服务统一接收。
func (p Protocol) SupportsEventSubscription() bool {
	if p == ProtocolONVIF || p == ProtocolXM {
		return true
	}
	lookup := extensionLookup.Load()
	return lookup != nil && (*lookup)(p)
}

// Valid 判断协议值是否受支持。
func (p Protocol) Valid() bool {
	switch p {
	case ProtocolRTSP, ProtocolONVIF, ProtocolGB28181, ProtocolXiaomi, ProtocolXM:
		return true
	default:
		lookup := extensionLookup.Load()
		return lookup != nil && (*lookup)(p)
	}
}

// RTSP 和 ONVIF 设备可为对讲单独选择回传协议。
const (
	TalkProtocolRTSP       = "rtsp"
	TalkProtocolMultitrans = "multitrans"
)

// EventType 表示算法/设备事件类型。
// 注意：baby_cry 仅用于提醒，禁止驱动任何执行器（见 algorithm/reminder.go）。
type EventType string

const (
	EventMotion          EventType = "motion"
	EventHuman           EventType = "human"
	EventSound           EventType = "sound"
	EventAreaIntrusion   EventType = "area_intrusion"
	EventLineCross       EventType = "line_cross"
	EventLoiter          EventType = "loiter"
	EventVideoTamper     EventType = "video_tamper"
	EventFaceRecognized  EventType = "face_recognized"
	EventBabyFaceCovered EventType = "baby_face_covered"
	EventBabyCry         EventType = "baby_cry"
	// EventGB28181Alarm 是国标设备上报的告警。安全约束：只生成提醒，
	// 绝不驱动云台/对讲/门锁等执行器，也不自动点流。
	EventGB28181Alarm EventType = "gb28181_alarm"
)

// Known 限制提醒、历史与筛选使用相同的公开事件类型。
func (t EventType) Known() bool {
	switch t {
	case EventMotion, EventHuman, EventSound, EventAreaIntrusion, EventLineCross, EventLoiter,
		EventBabyCry, EventGB28181Alarm, EventVideoTamper, EventFaceRecognized, EventBabyFaceCovered:
		return true
	}
	return false
}

// IsReminderOnly 判断事件是否只允许生成提醒，不得触发任何物理动作。
func (t EventType) IsReminderOnly() bool {
	return t == EventBabyCry || t == EventBabyFaceCovered || t == EventGB28181Alarm
}

// Capabilities 描述设备被平台承认的能力。
// 本结构只代表平台侧能力；平台停用不影响摄像头本体的本地能力。
type Capabilities struct {
	PTZ    bool `json:"ptz"`
	Audio  bool `json:"audio"`
	Talk   bool `json:"talk"`
	Record bool `json:"record"`
	Events bool `json:"events"`
}

// Device 是统一设备模型。
// StreamURL 是平台侧流地址（通常由 go2rtc 生成）；原始源地址由协议适配器持有。
type Device struct {
	TalkProtocol        string       `json:"talk_protocol,omitempty"`
	XiaomiSubtype       string       `json:"xiaomi_subtype,omitempty"`
	PreviewMode         string       `json:"preview_mode,omitempty"`
	PreviewBitrate      string       `json:"preview_bitrate,omitempty"`
	ONVIFVideo          string       `json:"onvif_video,omitempty"`
	ONVIFLowPreview     bool         `json:"onvif_low_preview,omitempty"`
	TranscodeH264       bool         `json:"transcode_h264"`
	PreferredMediaRoute string       `json:"preferred_media_route,omitempty"`
	ID                  string       `json:"id"`
	Name                string       `json:"name"`
	Protocol            Protocol     `json:"protocol"`
	StreamURL           string       `json:"stream_url"`
	SubStreamURL        string       `json:"sub_stream_url,omitempty"`
	Enabled             bool         `json:"enabled"`
	Capabilities        Capabilities `json:"capabilities"`
	// 原生设备须收到视频包。小米仅表示本地中继注册成功，不代表摄像机在线。
	StreamReady  bool `json:"stream_ready"`
	MediaInputs  int  `json:"media_inputs"`
	MediaReaders int  `json:"media_readers"`
	// StreamError 是最近一次媒体连接失败的脱敏原因。
	// 仅在 StreamReady=false 时有意义，供界面显示明确错误而非笼统占位。
	StreamError string `json:"stream_error,omitempty"`
	// AudioEnabled 是每设备声音采集（喇叭/静音）状态，冷启动默认 false（静音）。
	// 由后端维护并按设备回读，前端不得用 localStorage 乐观更新替代。
	AudioEnabled bool `json:"audio_enabled"`
}

// RecordingPlan 是每摄像头独立的录像保留计划。
// MaxBytes 为该设备录像目录的容量配额；到阈值后由清理逻辑自动覆盖最旧文件。
type RecordingPlan struct {
	RecordReminders    bool   `json:"record_reminders,omitempty"`
	EventWindowEnabled bool   `json:"event_window_enabled"`
	EventPreSeconds    int    `json:"event_pre_seconds"`
	EventPostSeconds   int    `json:"event_post_seconds"`
	SegmentMinutes     int    `json:"segment_minutes,omitempty"`
	Profile            string `json:"profile,omitempty"`
	TemporaryAudio     bool   `json:"-"`
	DisableEvents      bool   `json:"disable_events,omitempty"`
	DeviceID           string `json:"device_id"`
	Enabled            bool   `json:"enabled"`
	RetentionDays      int    `json:"retention_days"`
	MaxBytes           int64  `json:"max_bytes"`
	Audio              bool   `json:"audio"`
}

// AllowsEventRecording only authorizes local storage. It grants no device controls.
// Existing plans retain their original behavior until explicitly edited.
func (p RecordingPlan) AllowsEventRecording(kind EventType) bool {
	if !p.Enabled || p.DisableEvents || !kind.Known() {
		return false
	}
	if !p.EventWindowEnabled {
		return kind == EventMotion || kind == EventHuman
	}
	return !kind.IsReminderOnly() || p.RecordReminders
}

// DefaultEventWindow 为没有窗口设置的旧计划提供编辑默认值，保留明确的零预录。
func (p RecordingPlan) DefaultEventWindow() RecordingPlan {
	if p.EventPreSeconds == 0 && p.EventPostSeconds == 0 {
		p.EventPreSeconds, p.EventPostSeconds = 150, 150
	}
	return p
}

func (p RecordingPlan) ValidTimes() bool {
	p = p.DefaultEventWindow()
	return p.EventPreSeconds >= 0 && p.EventPreSeconds <= 3600 &&
		p.EventPostSeconds >= 1 && p.EventPostSeconds <= 3600 &&
		p.SegmentMinutes >= 0 && p.SegmentMinutes <= 60
}

// Event 是统一事件模型。Data 只允许包含类型、时间与占位标识，禁止携带原始媒体。
type Event struct {
	DeviceID  string                 `json:"device_id"`
	Type      EventType              `json:"type"`
	Timestamp time.Time              `json:"timestamp"`
	Data      map[string]interface{} `json:"data,omitempty"`
}

// PTZDirection 表示云台动作方向。
type PTZDirection string

const (
	PTZUp    PTZDirection = "up"
	PTZDown  PTZDirection = "down"
	PTZLeft  PTZDirection = "left"
	PTZRight PTZDirection = "right"
	PTZIn    PTZDirection = "in"
	PTZOut   PTZDirection = "out"
	PTZStop  PTZDirection = "stop"
)

// Valid 判断方向值是否合法。
func (d PTZDirection) Valid() bool {
	switch d {
	case PTZUp, PTZDown, PTZLeft, PTZRight, PTZIn, PTZOut, PTZStop:
		return true
	default:
		return false
	}
}

// PTZCommand 是一次云台动作。
// DurationMS 为 0 表示使用安全默认值；上限由 SafetyConfig 强制截断，不接受无限/持续指令。
type PTZCommand struct {
	Direction  PTZDirection `json:"direction"`
	DurationMS int          `json:"duration_ms,omitempty"`
	// Speed 是归一化速度（0~1），由 control 层按设备物理限位裁剪；0 表示使用 0.5。
	Speed float64 `json:"speed,omitempty"`
}

// Role 表示用户角色。执行器与设置类操作仅允许 RoleAdmin。
type Role string

const (
	RoleAdmin Role = "admin"
	RoleView  Role = "view"
	RoleEvent Role = "event"
)

// Valid 判断角色值是否合法。
func (r Role) Valid() bool {
	switch r {
	case RoleAdmin, RoleView, RoleEvent:
		return true
	default:
		return false
	}
}
