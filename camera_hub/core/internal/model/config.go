package model

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 是平台配置。所有凭据字段只允许通过 ${ENV_VAR} 从环境变量注入。
type Config struct {
	Server     ServerConfig
	Go2RTC     Go2RTCConfig
	Devices    []DeviceConfig
	Record     RecordConfig
	Transcode  TranscodeConfig
	MQTT       MQTTConfig
	Auth       AuthConfig
	Safety     SafetyConfig
	Algorithms AlgorithmConfig
	// GB28181 是国标平台侧（SIP UAS）配置。默认关闭，只有显式启用才监听 SIP 端口。
	// 安全约束：本段仅用于视频接入与点流，不提供任何执行器入口；告警只转提醒。
	GB28181 GB28181Config

	// DevicesFile 是设备配置的本地持久化文件（仅存 /data 本地，权限 0600）。
	DevicesFile string
	// SettingsFile 是可写设置的本地持久化文件（录像路径、算法配置等，权限 0600）。
	SettingsFile string
	// BroadcastDir 仅由部署入口指定，不随 Web 录像设置或备份导入变化。
	BroadcastDir string `json:"-"`
	// EmbedTokenFile 是嵌入令牌的本地持久化文件（只存摘要，权限 0600）。
	// 命令行 -embed-token-file 优先；默认 /data/camera-hub/embed_tokens.json。
	EmbedTokenFile string
}

// AlgorithmConfig 是算法配置。Action 只能是 notify（仅提醒），
// 永不接受任何执行器动作，从结构层面杜绝算法驱动云台/对讲。
type AlgorithmConfig struct {
	Paused  string
	Enabled bool
	Model   string
	Devices string // Comma-separated IDs for opt-in local analysis.
	// nil 表示旧版全局选择。空对象明确表示全部只使用设备上报，不能省略。
	Targets    map[string][]string `json:"targets"`
	Confidence float64             // 置信度阈值，范围 (0,1]
	Action     string              // 只允许 "notify"
}

// AlgorithmModels 返回去重后的本地分析模型。Model 继续使用字符串字段，
// 逗号分隔值用于兼容旧配置，同时允许多个模型并行运行。
func AlgorithmModels(cfg AlgorithmConfig) []string {
	seen := make(map[string]bool)
	var out []string
	for _, item := range strings.Split(cfg.Model, ",") {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func SupportedAlgorithmModel(model string) bool {
	return AlgorithmEvent(model) != ""
}

// AlgorithmEvent 只映射语义相同的告警。音量变化不能替代哭声分类。
func AlgorithmEvent(name string) EventType {
	switch name {
	case "local-motion":
		return EventMotion
	case "local-human":
		return EventHuman
	case "local-face":
		return EventFaceRecognized
	case "local-baby-cover":
		return EventBabyFaceCovered
	case "local-sound":
		return EventSound
	case "local-cry":
		return EventBabyCry
	}
	return ""
}

func RequiresAudio(name string) bool {
	return name == "local-sound" || name == "local-cry"
}

// ModelsFor 供调度器和 HA 共用。返回配置范围内、设备具备输入条件的项目，
// 不把 HA 的暂停状态混入选择，否则暂停后无法再次开启。
func (cfg AlgorithmConfig) ModelsFor(d Device) []string {
	if !d.Enabled || d.ID == "" {
		return nil
	}
	var candidates []string
	if cfg.Targets != nil {
		candidates = cfg.Targets[d.ID]
	} else {
		if cfg.Devices != "" && !strings.Contains(","+cfg.Devices+",", ","+d.ID+",") {
			return nil
		}
		candidates = AlgorithmModels(cfg)
	}
	var selected []string
	for _, name := range candidates {
		if !SupportedAlgorithmModel(name) || (RequiresAudio(name) && !d.Capabilities.Audio) {
			continue
		}
		if cfg.Targets == nil && cfg.Devices == "" && name != "local-motion" && name != "local-sound" {
			continue
		}
		selected = append(selected, name)
	}
	return selected
}

// NormalizeAlgorithm 把算法配置归一化到安全默认；非法动作一律回退为 notify。
func NormalizeAlgorithm(cfg AlgorithmConfig) AlgorithmConfig {
	cfg.Model = strings.Join(AlgorithmModels(cfg), ",")
	if cfg.Confidence <= 0 || cfg.Confidence > 1 {
		cfg.Confidence = 0.7
	}
	if cfg.Action != "notify" {
		cfg.Action = "notify"
	}
	return cfg
}

// ValidAlgorithmAction 判断事件动作是否合法（仅 notify）。
func ValidAlgorithmAction(action string) bool { return action == "notify" }

// GB28181Config 是 GB/T 28181 平台侧（SIP UAS）配置。
// 安全约束：
//  1. 默认禁用，只有显式启用才会绑定 SIP 端口与 RTP 端口；
//  2. 密码只能来自 ${ENV_VAR} 占位符或环境变量，绝不写入配置文件/日志；
//  3. 启用但没有密码时由服务层拒绝启动（fail-closed），不接受匿名注册；
//  4. 本服务只做视频接入与点流，不驱动云台/对讲/门锁等执行器，告警只转提醒。
type GB28181Config struct {
	Enabled            bool
	SIPListen          string   // SIP UDP 监听地址，默认 ":5060"
	ServerID           string   // 20 位平台国标编号
	Realm              string   // SIP Digest 认证域
	Password           string   // 认证密钥，只允许环境变量注入
	MediaTransport     string   // udp | tcp-passive | tcp-active
	PortRange          string   // RTP 端口池 "lo-hi"
	HeartbeatInterval  string   // 心跳期望间隔（Go duration 字符串）
	CatalogInterval    string   // 目录刷新间隔（Go duration 字符串）
	AllowedDeviceIDs   []string // 设备编号白名单，空表示不限制
	StrictAuth         bool     // 未配置密码时拒绝注册
	StreamSourceListen string   // 本地 H264 Annex-B over HTTP 源监听，仅允许环回地址
	AutoPlayOnRegister bool     // 设备目录上线后是否自动点流并注册进 go2rtc
}

// GB28181EnvPrefix 是国标配置的环境变量前缀。
// 加载项 /data 下的旧 config.yaml 不会被覆盖，因此这些环境变量必须优先于文件值。
const GB28181EnvPrefix = "CAMERA_HUB_GB28181_"

// ApplyGB28181Env 让环境变量优先于 config.yaml：环境变量存在即生效。
// 布尔值解析失败时保留文件值，避免拼写错误把服务意外打开。
func ApplyGB28181Env(cfg GB28181Config) GB28181Config {
	for _, item := range []struct {
		env string
		dst *string
	}{
		{"SIP_LISTEN", &cfg.SIPListen},
		{"SERVER_ID", &cfg.ServerID},
		{"REALM", &cfg.Realm},
		{"PASSWORD", &cfg.Password},
		{"MEDIA_TRANSPORT", &cfg.MediaTransport},
		{"PORT_RANGE", &cfg.PortRange},
		{"STREAM_SOURCE_LISTEN", &cfg.StreamSourceListen},
	} {
		if value, ok := os.LookupEnv(GB28181EnvPrefix + item.env); ok {
			*item.dst = value
		}
	}
	for _, item := range []struct {
		env string
		dst *bool
	}{
		{"ENABLED", &cfg.Enabled},
		{"STRICT_AUTH", &cfg.StrictAuth},
		{"AUTO_PLAY_ON_REGISTER", &cfg.AutoPlayOnRegister},
	} {
		if value, ok := os.LookupEnv(GB28181EnvPrefix + item.env); ok {
			if parsed, err := strconv.ParseBool(strings.TrimSpace(value)); err == nil {
				*item.dst = parsed
			}
		}
	}
	return cfg
}

// NormalizeGB28181 把国标配置归一化到安全默认值。
// 未显式启用时不做严格校验，避免历史配置中的占位符影响主程序启动。
func NormalizeGB28181(cfg GB28181Config) GB28181Config {
	if strings.TrimSpace(cfg.SIPListen) == "" {
		cfg.SIPListen = ":5060"
	}
	if strings.TrimSpace(cfg.ServerID) == "" {
		cfg.ServerID = "34020000002000000001"
	}
	if strings.TrimSpace(cfg.Realm) == "" {
		cfg.Realm = "3402000000"
	}
	if strings.TrimSpace(cfg.MediaTransport) == "" {
		cfg.MediaTransport = "udp"
	}
	if strings.TrimSpace(cfg.PortRange) == "" {
		cfg.PortRange = "30000-30050"
	}
	if strings.TrimSpace(cfg.HeartbeatInterval) == "" {
		cfg.HeartbeatInterval = "60s"
	}
	if strings.TrimSpace(cfg.CatalogInterval) == "" {
		cfg.CatalogInterval = "30m"
	}
	if strings.TrimSpace(cfg.StreamSourceListen) == "" {
		cfg.StreamSourceListen = "127.0.0.1:19850"
	}
	// 示例占位符视为未配置，防止把 "<...>" 当作真实密码或端口范围。
	if strings.HasPrefix(strings.TrimSpace(cfg.Password), "<") {
		cfg.Password = ""
	}
	if strings.HasPrefix(strings.TrimSpace(cfg.PortRange), "<") {
		cfg.PortRange = "30000-30050"
	}
	return cfg
}

// TranscodeConfig 控制 H.265 -> H.264 转码路数。
// J3455 硬转码能力有限，默认最多 1 路，超出路数的流回退为不转码。
type TranscodeConfig struct {
	Enabled       bool
	MaxConcurrent int
	TargetCodec   string
}

// ServerConfig 只监听配置指定的地址；config.example.yaml 使用占位符，部署时改为内网地址。
type ServerConfig struct {
	Listen         string
	ReadTimeoutMS  int
	WriteTimeoutMS int
}

// Go2RTCConfig 指向本地 go2rtc 实例的 REST API，用于动态增删流。
type Go2RTCConfig struct {
	Enabled bool
	APIURL  string
}

// DeviceConfig 是单个设备的配置；协议专有字段按 protocol 取用。
type DeviceConfig struct {
	TalkProtocol string `json:"talk_protocol,omitempty"`
	ID           string
	Name         string
	Protocol     Protocol
	Enabled      bool
	StreamURL    string
	SubStreamURL string

	// RTSP 原始源（由 go2rtc 消费，平台不实现 RTSP/RTP 协议栈）。
	RTSPURL    string
	XMEndpoint string
	XMChannel  int

	// ONVIF 专有字段。
	XiaomiSubtype  string
	PreviewMode    string
	PreviewBitrate string
	ONVIFVideo     string
	ONVIFEndpoint  string
	ONVIFProfile   string
	// 只为实时预览自动选择低分辨率配置，显式设置的主配置仍供录像与检测使用。
	ONVIFLowPreview bool `json:"onvif_low_preview,omitempty"`
	Username        string
	Password        string

	// GB28181 专有字段：外部媒体服务器（如 ZLMediaKit）REST 适配器。
	// 设备编号与密码均为占位符，密码只从环境变量注入，不硬编码。
	GB28181Channel      string
	GB28181DeviceID     string
	GB28181Password     string
	MediaServerURL      string
	MediaServerPlayPath string

	// 小米专有字段：仅保存设备本地标识，账号由用户本地填入，平台不硬编码。
	XiaomiDeviceID string
	XiaomiModel    string

	// 小米原生 H.265 需转 H.264；是否为本设备启用转码由配置决定。
	TranscodeH264 bool

	// 每设备独立录像保留策略（优先级高于全局 Record 配置）。
	RetentionDays int
	MaxBytes      int64

	Capabilities Capabilities
}

// NormalizeTalkProtocol 在旧配置、静态配置和设备写入时统一验证对讲选项。
// 其他接入方式继续使用各自的原生对讲，不能指定 RTSP 回传或 MULTITRANS。
func (c *DeviceConfig) NormalizeTalkProtocol() error {
	if c.Protocol != ProtocolRTSP && c.Protocol != ProtocolONVIF {
		if c.TalkProtocol != "" {
			return fmt.Errorf("%w: 仅 RTSP 和 ONVIF 设备可设置 talk_protocol", ErrUnsupported)
		}
		return nil
	}
	switch c.TalkProtocol {
	case "":
		c.TalkProtocol = TalkProtocolRTSP
	case TalkProtocolRTSP, TalkProtocolMultitrans:
	default:
		return fmt.Errorf("%w: talk_protocol 仅支持 rtsp 或 multitrans", ErrUnsupported)
	}
	return nil
}

// IsPlaceholder 判断是否为示例配置中的占位设备（关键字段以 < 开头）。
// 此类设备不应加载，避免前端出现"演示设备"占位提示。
func (c DeviceConfig) IsPlaceholder() bool {
	fields := []string{c.ID, c.Name, c.RTSPURL, c.ONVIFEndpoint, c.GB28181DeviceID, c.XiaomiDeviceID, c.Username}
	for _, value := range fields {
		if strings.HasPrefix(strings.TrimSpace(value), "<") {
			return true
		}
	}
	return false
}

// RecordConfig 控制本地录像。Audio 默认 false，且开启需管理员会话（见 control/session.go）。
type RecordConfig struct {
	Dir                 string
	Days                int
	MaxGB               int
	SegmentSeconds      int
	Audio               bool
	MotionRecordSeconds int
}

// MQTTConfig 仅用于本地 MQTT  brokers；凭据从环境变量注入。
type MQTTConfig struct {
	Enabled   bool
	BrokerURL string
	ClientID  string
	Username  string
	Password  string
}

// AuthConfig 管理管理员账号。UserFile 只保存用户名与密码摘要，绝不保存明文。
// TokenFile 仅为兼容旧配置占位符而保留，作为 UserFile 的回退来源。
// PBKDF2Iterations 为密码派生迭代次数，<=0 时使用安全默认（10 万次）。
type AuthConfig struct {
	UserFile         string
	TokenFile        string
	PBKDF2Iterations int
}

// SafetyConfig 是安全策略。所有默认值偏向安全，且运行期"一键安全停"优先级最高。
type SafetyConfig struct {
	PTZMaxDurationMS  int
	PTZCooldownMS     int
	PTZMinX           float64
	PTZMaxX           float64
	PTZMinY           float64
	PTZMaxY           float64
	TalkMaxDurationMS int

	// EgressAllowlist 是出站白名单（IP 或 CIDR）。默认仅允许环回与 RFC1918 私网。
	EgressAllowlist []string
}

// PTZMaxDuration 返回云台单次动作硬上限。
func (c SafetyConfig) PTZMaxDuration() time.Duration {
	if c.PTZMaxDurationMS <= 0 {
		return 2 * time.Second
	}
	return time.Duration(c.PTZMaxDurationMS) * time.Millisecond
}

// PTZCooldown 返回连续云台指令冷却间隔。
func (c SafetyConfig) PTZCooldown() time.Duration {
	if c.PTZCooldownMS <= 0 {
		return time.Second
	}
	return time.Duration(c.PTZCooldownMS) * time.Millisecond
}

// TalkMaxDuration 返回对讲 push-to-talk 会话硬上限。
func (c SafetyConfig) TalkMaxDuration() time.Duration {
	if c.TalkMaxDurationMS <= 0 {
		return 0
	}
	return time.Duration(c.TalkMaxDurationMS) * time.Millisecond
}

// DefaultConfig 返回安全默认值。默认不启用任何执行器、不录制音频、不出站。
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{Listen: "127.0.0.1:8080", ReadTimeoutMS: 10000, WriteTimeoutMS: 10000},
		Go2RTC: Go2RTCConfig{Enabled: true},
		// 录像默认落在 HA 加载项 /data 挂载点；部署层可挂载 NAS 到该目录。
		Record:     RecordConfig{Dir: "/data/recordings", Days: 7, MaxGB: 20, SegmentSeconds: 300, Audio: false, MotionRecordSeconds: 30},
		Transcode:  TranscodeConfig{Enabled: true, MaxConcurrent: 1, TargetCodec: "H264"},
		Algorithms: AlgorithmConfig{Enabled: false, Model: "", Confidence: 0.7, Action: "notify"},
		// 国标平台端默认关闭；密码不设默认值，启用时必须由环境变量注入。
		GB28181: GB28181Config{
			Enabled:            false,
			SIPListen:          ":5060",
			ServerID:           "34020000002000000001",
			Realm:              "3402000000",
			MediaTransport:     "udp",
			PortRange:          "30000-30050",
			HeartbeatInterval:  "60s",
			CatalogInterval:    "30m",
			StrictAuth:         true,
			StreamSourceListen: "127.0.0.1:19850",
		},
		Auth:           AuthConfig{PBKDF2Iterations: 100000},
		DevicesFile:    "devices.json",
		SettingsFile:   "settings.json",
		EmbedTokenFile: "/data/camera-hub/embed_tokens.json",
		Safety: SafetyConfig{
			PTZMaxDurationMS:  2000,
			PTZCooldownMS:     1000,
			PTZMinX:           -1,
			PTZMaxX:           1,
			PTZMinY:           -1,
			PTZMaxY:           1,
			TalkMaxDurationMS: 0,
		},
	}
}

// LoadConfig 读取并解析配置文件。
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置失败: %w", err)
	}
	root, err := parseYAML(data)
	if err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	cfg := DefaultConfig()

	if section := getMap(root, "server"); section != nil {
		cfg.Server.Listen = getString(section, "listen", cfg.Server.Listen)
		cfg.Server.ReadTimeoutMS = getInt(section, "read_timeout_ms", cfg.Server.ReadTimeoutMS)
		cfg.Server.WriteTimeoutMS = getInt(section, "write_timeout_ms", cfg.Server.WriteTimeoutMS)
	}
	if section := getMap(root, "go2rtc"); section != nil {
		cfg.Go2RTC.Enabled = getBool(section, "enabled", cfg.Go2RTC.Enabled)
		cfg.Go2RTC.APIURL = getString(section, "api_url", cfg.Go2RTC.APIURL)
	}
	if v, ok := os.LookupEnv("CAMERA_HUB_GO2RTC_ENABLED"); ok {
		if enabled, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			cfg.Go2RTC.Enabled = enabled
		}
	}
	if section := getMap(root, "record"); section != nil {
		cfg.Record.Dir = getString(section, "dir", cfg.Record.Dir)
		cfg.Record.Days = getInt(section, "days", cfg.Record.Days)
		cfg.Record.MaxGB = getInt(section, "max_gb", cfg.Record.MaxGB)
		cfg.Record.SegmentSeconds = getInt(section, "segment_seconds", cfg.Record.SegmentSeconds)
		cfg.Record.Audio = getBool(section, "audio", cfg.Record.Audio)
		cfg.Record.MotionRecordSeconds = getInt(section, "motion_record_seconds", cfg.Record.MotionRecordSeconds)
	}
	// 加载项不会覆盖已有 YAML，环境变量允许升级后显式启用录音。
	if v, ok := os.LookupEnv("CAMERA_HUB_RECORD_AUDIO"); ok {
		cfg.Record.Audio = v == "true"
	}
	// record.dir 支持 ${CAMERA_HUB_RECORD_PATH} 环境变量（部署层挂载 NAS 后的本地路径）。
	// 环境变量未设置时 ExpandEnv 会得到空串；未替换的示例占位符也要回退，保证开箱可用。
	if cfg.Record.Dir == "" || strings.HasPrefix(cfg.Record.Dir, "<") {
		cfg.Record.Dir = "/data/recordings"
	}
	if section := getMap(root, "transcode"); section != nil {
		cfg.Transcode.Enabled = getBool(section, "enabled", cfg.Transcode.Enabled)
		cfg.Transcode.MaxConcurrent = getInt(section, "max_concurrent", cfg.Transcode.MaxConcurrent)
		cfg.Transcode.TargetCodec = getString(section, "target_codec", cfg.Transcode.TargetCodec)
	}
	if cfg.Transcode.MaxConcurrent < 1 {
		cfg.Transcode.MaxConcurrent = 1
	}
	if cfg.Transcode.MaxConcurrent > 2 {
		cfg.Transcode.MaxConcurrent = 2 // J3455 硬转码能力上限
	}
	if section := getMap(root, "mqtt"); section != nil {
		cfg.MQTT.Enabled = getBool(section, "enabled", cfg.MQTT.Enabled)
		cfg.MQTT.BrokerURL = getString(section, "broker_url", cfg.MQTT.BrokerURL)
		cfg.MQTT.ClientID = getString(section, "client_id", cfg.MQTT.ClientID)
		cfg.MQTT.Username = getString(section, "username", cfg.MQTT.Username)
		cfg.MQTT.Password = getString(section, "password", cfg.MQTT.Password)
	}
	if section := getMap(root, "auth"); section != nil {
		cfg.Auth.UserFile = getString(section, "user_file", cfg.Auth.UserFile)
		// 兼容旧配置：token_file 占位符视为 user_file 的回退来源。
		if cfg.Auth.UserFile == "" || strings.HasPrefix(cfg.Auth.UserFile, "<") {
			cfg.Auth.UserFile = getString(section, "token_file", cfg.Auth.UserFile)
		}
		cfg.Auth.PBKDF2Iterations = getInt(section, "pbkdf2_iterations", cfg.Auth.PBKDF2Iterations)
	}
	if cfg.Auth.PBKDF2Iterations < 1 {
		cfg.Auth.PBKDF2Iterations = 100000
	}
	if cfg.Auth.PBKDF2Iterations > 1000000 {
		cfg.Auth.PBKDF2Iterations = 1000000 // 防止配置把登录耗时拖到不可用
	}
	if section := getMap(root, "algorithms"); section != nil {
		cfg.Algorithms.Enabled = getBool(section, "enabled", cfg.Algorithms.Enabled)
		cfg.Algorithms.Model = getString(section, "model", cfg.Algorithms.Model)
		cfg.Algorithms.Confidence = getFloat(section, "confidence", cfg.Algorithms.Confidence)
		cfg.Algorithms.Action = getString(section, "action", cfg.Algorithms.Action)
	}
	cfg.Algorithms = NormalizeAlgorithm(cfg.Algorithms)
	// 国标平台端：先读 config.yaml，再让环境变量覆盖（兼容未更新配置文件的老用户）。
	if section := getMap(root, "gb28181"); section != nil {
		cfg.GB28181.Enabled = getBool(section, "enabled", cfg.GB28181.Enabled)
		cfg.GB28181.SIPListen = getString(section, "sip_listen", cfg.GB28181.SIPListen)
		cfg.GB28181.ServerID = getString(section, "server_id", cfg.GB28181.ServerID)
		cfg.GB28181.Realm = getString(section, "realm", cfg.GB28181.Realm)
		cfg.GB28181.Password = getString(section, "password", cfg.GB28181.Password)
		cfg.GB28181.MediaTransport = getString(section, "media_transport", cfg.GB28181.MediaTransport)
		cfg.GB28181.PortRange = getString(section, "port_range", cfg.GB28181.PortRange)
		cfg.GB28181.HeartbeatInterval = getString(section, "heartbeat_interval", cfg.GB28181.HeartbeatInterval)
		cfg.GB28181.CatalogInterval = getString(section, "catalog_interval", cfg.GB28181.CatalogInterval)
		cfg.GB28181.AllowedDeviceIDs = getStringList(section, "allowed_device_ids")
		cfg.GB28181.StrictAuth = getBool(section, "strict_auth", cfg.GB28181.StrictAuth)
		cfg.GB28181.StreamSourceListen = getString(section, "stream_source_listen", cfg.GB28181.StreamSourceListen)
		cfg.GB28181.AutoPlayOnRegister = getBool(section, "auto_play_on_register", cfg.GB28181.AutoPlayOnRegister)
	}
	cfg.GB28181 = NormalizeGB28181(ApplyGB28181Env(cfg.GB28181))
	// 注意：这里不做"启用但无密码则报错"的硬失败。国标服务会在启动时自行拒绝并记日志，
	// 避免一个错误的环境变量导致整个摄像头平台（含 RTSP/ONVIF）不可用。
	cfg.DevicesFile = getString(root, "devices_file", cfg.DevicesFile)
	cfg.SettingsFile = getString(root, "settings_file", cfg.SettingsFile)
	// 嵌入令牌文件路径：命令行 -embed-token-file 优先级更高（在 main 中覆盖）。
	cfg.EmbedTokenFile = getString(root, "embed_token_file", cfg.EmbedTokenFile)
	if cfg.DevicesFile == "" || strings.HasPrefix(cfg.DevicesFile, "<") {
		cfg.DevicesFile = "devices.json"
	}
	if cfg.SettingsFile == "" || strings.HasPrefix(cfg.SettingsFile, "<") {
		cfg.SettingsFile = "settings.json"
	}
	if cfg.EmbedTokenFile == "" || strings.HasPrefix(cfg.EmbedTokenFile, "<") {
		cfg.EmbedTokenFile = "/data/camera-hub/embed_tokens.json"
	}
	if section := getMap(root, "safety"); section != nil {
		cfg.Safety.PTZMaxDurationMS = getInt(section, "ptz_max_duration_ms", cfg.Safety.PTZMaxDurationMS)
		cfg.Safety.PTZCooldownMS = getInt(section, "ptz_cooldown_ms", cfg.Safety.PTZCooldownMS)
		cfg.Safety.PTZMinX = getFloat(section, "ptz_min_x", cfg.Safety.PTZMinX)
		cfg.Safety.PTZMaxX = getFloat(section, "ptz_max_x", cfg.Safety.PTZMaxX)
		cfg.Safety.PTZMinY = getFloat(section, "ptz_min_y", cfg.Safety.PTZMinY)
		cfg.Safety.PTZMaxY = getFloat(section, "ptz_max_y", cfg.Safety.PTZMaxY)
		cfg.Safety.TalkMaxDurationMS = getInt(section, "talk_max_duration_ms", cfg.Safety.TalkMaxDurationMS)
		cfg.Safety.EgressAllowlist = getStringList(section, "egress_allowlist")
	}
	// 硬上限：配置文件不得把单次动作放宽到 2 秒以上。
	if cfg.Safety.PTZMaxDurationMS <= 0 || cfg.Safety.PTZMaxDurationMS > 2000 {
		cfg.Safety.PTZMaxDurationMS = 2000
	}
	for _, raw := range getList(root, "devices") {
		section, ok := raw.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("配置项 devices 的元素必须是映射")
		}
		device := DeviceConfig{
			ID:           getString(section, "id", ""),
			Name:         getString(section, "name", ""),
			Protocol:     Protocol(getString(section, "protocol", "")),
			Enabled:      getBool(section, "enabled", false),
			StreamURL:    getString(section, "stream_url", ""),
			SubStreamURL: getString(section, "sub_stream_url", ""),
			RTSPURL:      getString(section, "rtsp_url", ""),
			XMEndpoint:   getString(section, "xm_endpoint", ""), XMChannel: getInt(section, "xm_channel", 0),
			XiaomiSubtype: getString(section, "xiaomi_subtype", ""), PreviewMode: getString(section, "preview_mode", ""), PreviewBitrate: getString(section, "preview_bitrate", ""), ONVIFVideo: getString(section, "onvif_video", ""),
			ONVIFEndpoint:       getString(section, "onvif_endpoint", ""),
			ONVIFProfile:        getString(section, "onvif_profile", ""),
			ONVIFLowPreview:     getBool(section, "onvif_low_preview", false),
			Username:            getString(section, "username", ""),
			Password:            getString(section, "password", ""),
			GB28181Channel:      getString(section, "gb28181_channel", ""),
			GB28181DeviceID:     getString(section, "gb28181_device_id", ""),
			GB28181Password:     getString(section, "gb28181_password", ""),
			MediaServerURL:      getString(section, "media_server_url", ""),
			MediaServerPlayPath: getString(section, "media_server_play_path", "/api/play"),
			XiaomiDeviceID:      getString(section, "xiaomi_device_id", ""),
			XiaomiModel:         getString(section, "xiaomi_model", ""),
			TranscodeH264:       getBool(section, "transcode_h264", false),
			RetentionDays:       getInt(section, "retention_days", cfg.Record.Days),
			MaxBytes:            int64(getInt(section, "max_bytes_mb", cfg.Record.MaxGB*1024)) * 1024 * 1024,
		}
		if caps := getMap(section, "capabilities"); caps != nil {
			device.Capabilities = Capabilities{
				PTZ:    getBool(caps, "ptz", false),
				Audio:  getBool(caps, "audio", false),
				Talk:   getBool(caps, "talk", false),
				Record: getBool(caps, "record", false),
				Events: getBool(caps, "events", false),
			}
		}
		// 示例配置中的 <...> 占位设备不加载，避免前端出现"演示设备"占位提示。
		if device.IsPlaceholder() {
			continue
		}
		if device.ID == "" || !device.Protocol.Valid() {
			return nil, fmt.Errorf("设备配置项缺少合法 id 或 protocol")
		}
		if value := section["talk_protocol"]; value != nil {
			if _, ok := value.(string); !ok {
				return nil, fmt.Errorf("%w: talk_protocol 必须为字符串", ErrUnsupported)
			}
			device.TalkProtocol = getString(section, "talk_protocol", "")
		}
		if err := device.NormalizeTalkProtocol(); err != nil {
			return nil, err
		}
		cfg.Devices = append(cfg.Devices, device)
	}
	return cfg, nil
}

func getString(m map[string]interface{}, key, def string) string {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	s, ok := v.(string)
	if !ok {
		return def
	}
	return os.ExpandEnv(s)
}

func getBool(m map[string]interface{}, key string, def bool) bool {
	if m == nil {
		return def
	}
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		s := os.ExpandEnv(v)
		if s == "" {
			return def
		}
		b, err := strconv.ParseBool(s)
		if err == nil {
			return b
		}
	case int64:
		return v != 0
	case float64:
		return v != 0
	}
	return def
}

func getInt(m map[string]interface{}, key string, def int) int {
	if m == nil {
		return def
	}
	switch v := m[key].(type) {
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		s := os.ExpandEnv(v)
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return int(i)
		}
	}
	return def
}

func getFloat(m map[string]interface{}, key string, def float64) float64 {
	if m == nil {
		return def
	}
	switch v := m[key].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case string:
		s := os.ExpandEnv(v)
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
	}
	return def
}

func getMap(m map[string]interface{}, key string) map[string]interface{} {
	if m == nil {
		return nil
	}
	mapValue, _ := m[key].(map[string]interface{})
	return mapValue
}

func getList(m map[string]interface{}, key string) []interface{} {
	if m == nil {
		return nil
	}
	listValue, _ := m[key].([]interface{})
	return listValue
}

func getStringList(m map[string]interface{}, key string) []string {
	values := getList(m, key)
	out := make([]string, 0, len(values))
	for _, value := range values {
		if s, ok := value.(string); ok {
			out = append(out, os.ExpandEnv(s))
		}
	}
	return out
}
