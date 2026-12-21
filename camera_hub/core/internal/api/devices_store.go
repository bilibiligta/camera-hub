package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"camera-hub/internal/model"
)

// 编辑时省略字段保留原值，明确提交空字符串才恢复默认回传协议。
type talkProtocolField struct {
	value   string
	present bool
}

func (f *talkProtocolField) UnmarshalJSON(data []byte) error {
	var value *string
	if err := json.Unmarshal(data, &value); err != nil || value == nil {
		return fmt.Errorf("%w: talk_protocol 必须为字符串", model.ErrUnsupported)
	}
	f.value, f.present = *value, true
	return nil
}

// 省略和 false 含义不同，不接受 null 或字符串等会导致误关的值。
type lowPreviewField struct {
	value, present bool
}

func (f *lowPreviewField) UnmarshalJSON(data []byte) error {
	var value *bool
	if err := json.Unmarshal(data, &value); err != nil || value == nil {
		return fmt.Errorf("%w: onvif_low_preview 必须为布尔值", model.ErrUnsupported)
	}
	f.value, f.present = *value, true
	return nil
}

// devicePayload 是设备 CRUD 的对外 DTO（snake_case 字段）。
// 凭据字段留空表示保持原值；对外 API 绝不回显明文密码。
type devicePayload struct {
	TalkProtocol        talkProtocolField  `json:"talk_protocol"`
	XMEndpoint          string             `json:"xm_endpoint,omitempty"`
	XMChannel           *int               `json:"xm_channel,omitempty"`
	ID                  string             `json:"id,omitempty"`
	Name                string             `json:"name"`
	Protocol            model.Protocol     `json:"protocol"`
	Enabled             bool               `json:"enabled"`
	StreamURL           string             `json:"stream_url,omitempty"`
	SubStreamURL        string             `json:"sub_stream_url,omitempty"`
	RTSPURL             string             `json:"rtsp_url,omitempty"`
	XiaomiSubtype       string             `json:"xiaomi_subtype,omitempty"`
	PreviewMode         string             `json:"preview_mode,omitempty"`
	PreviewBitrate      string             `json:"preview_bitrate,omitempty"`
	ONVIFVideo          string             `json:"onvif_video,omitempty"`
	ONVIFEndpoint       string             `json:"onvif_endpoint,omitempty"`
	ONVIFProfile        string             `json:"onvif_profile,omitempty"`
	ONVIFLowPreview     lowPreviewField    `json:"onvif_low_preview"`
	Username            string             `json:"username,omitempty"`
	Password            string             `json:"password,omitempty"`
	GB28181Channel      string             `json:"gb28181_channel,omitempty"`
	GB28181DeviceID     string             `json:"gb28181_device_id,omitempty"`
	GB28181Password     string             `json:"gb28181_password,omitempty"`
	MediaServerURL      string             `json:"media_server_url,omitempty"`
	MediaServerPlayPath string             `json:"media_server_play_path,omitempty"`
	XiaomiDeviceID      string             `json:"xiaomi_device_id,omitempty"`
	XiaomiModel         string             `json:"xiaomi_model,omitempty"`
	TranscodeH264       bool               `json:"transcode_h264"`
	RetentionDays       int                `json:"retention_days"`
	MaxBytesMB          int64              `json:"max_bytes_mb"`
	Capabilities        model.Capabilities `json:"capabilities"`
}

// toConfig 把 DTO 转为设备配置。缺省的录像策略使用安全兜底值。
func (p devicePayload) toConfig(create bool) model.DeviceConfig {
	retention := p.RetentionDays
	if create && retention <= 0 {
		retention = 7
	}
	maxBytes := p.MaxBytesMB
	if create && maxBytes <= 0 {
		maxBytes = 10240 // 10GB 默认配额
	}
	playPath := p.MediaServerPlayPath
	if create && playPath == "" {
		playPath = "/api/play"
	}
	channel := -1
	if p.XMChannel != nil {
		channel = *p.XMChannel
	}
	talk := p.TalkProtocol.value
	if p.TalkProtocol.present && talk == "" && (p.Protocol == model.ProtocolRTSP || p.Protocol == model.ProtocolONVIF) {
		talk = model.TalkProtocolRTSP
	}
	return model.DeviceConfig{
		TalkProtocol: talk,
		XMEndpoint:   p.XMEndpoint, XMChannel: channel,
		ID:            strings.TrimSpace(p.ID),
		Name:          strings.TrimSpace(p.Name),
		Protocol:      p.Protocol,
		Enabled:       p.Enabled,
		StreamURL:     p.StreamURL,
		SubStreamURL:  p.SubStreamURL,
		RTSPURL:       p.RTSPURL,
		XiaomiSubtype: p.XiaomiSubtype, PreviewMode: p.PreviewMode, PreviewBitrate: p.PreviewBitrate, ONVIFVideo: p.ONVIFVideo,
		ONVIFEndpoint:       p.ONVIFEndpoint,
		ONVIFProfile:        p.ONVIFProfile,
		ONVIFLowPreview:     p.ONVIFLowPreview.value,
		Username:            p.Username,
		Password:            p.Password,
		GB28181Channel:      p.GB28181Channel,
		GB28181DeviceID:     p.GB28181DeviceID,
		GB28181Password:     p.GB28181Password,
		MediaServerURL:      p.MediaServerURL,
		MediaServerPlayPath: playPath,
		XiaomiDeviceID:      p.XiaomiDeviceID,
		XiaomiModel:         p.XiaomiModel,
		TranscodeH264:       p.TranscodeH264,
		RetentionDays:       retention,
		MaxBytes:            maxBytes * 1024 * 1024,
		Capabilities:        p.Capabilities,
	}
}

// deviceStore 把设备配置持久化到本地 JSON 文件。
// 凭据随设备配置一起落 /data 本地，文件 0600、父目录 0700，不上传、不写日志。
type deviceStore struct {
	mu   sync.Mutex
	path string
}

func newDeviceStore(path string) *deviceStore {
	path = strings.TrimSpace(path)
	if path == "" || strings.HasPrefix(path, "<") {
		path = "devices.json"
	}
	return &deviceStore{path: path}
}

// load 读取设备列表；文件不存在时返回 nil（此时回退到配置文件里的设备）。
func (s *deviceStore) load() ([]model.DeviceConfig, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取设备配置失败: %w", err)
	}
	var configs []model.DeviceConfig
	if err := json.Unmarshal(data, &configs); err != nil {
		return nil, fmt.Errorf("解析设备配置失败: %w", err)
	}
	return configs, nil
}

// save 原子化写入设备列表，权限 0600、父目录 0700。
func (s *deviceStore) save(configs []model.DeviceConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if configs == nil {
		configs = make([]model.DeviceConfig, 0)
	}
	data, err := json.MarshalIndent(configs, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(s.path); dir != "." {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Chmod(s.path, 0600)
}
