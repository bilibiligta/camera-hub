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

// runtimeSettings 是可运行期修改并持久化的设置子集。
// 不含任何凭据；动作字段永远只能是 notify。
type runtimeSettings struct {
	Rules         map[string]bool       `json:"rules,omitempty"`
	RecordingPath string                `json:"recording_path"`
	Record        runtimeRecordSettings `json:"record"`
	Algorithms    model.AlgorithmConfig `json:"algorithms"`
}

type runtimeRecordSettings struct {
	Days  int `json:"days"`
	MaxGB int `json:"max_gb"`
}

// settingsStore 把可写设置持久化到本地 JSON 文件（0600，父目录 0700）。
type settingsStore struct {
	mu   sync.Mutex
	path string
}

func newSettingsStore(path string) *settingsStore {
	path = strings.TrimSpace(path)
	if path == "" || strings.HasPrefix(path, "<") {
		path = "settings.json"
	}
	return &settingsStore{path: path}
}

// load 读取设置；文件不存在时返回 nil。
func (s *settingsStore) load() (*runtimeSettings, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取设置失败: %w", err)
	}
	var stored runtimeSettings
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("解析设置失败: %w", err)
	}
	return &stored, nil
}

// save 原子化写入设置，权限 0600、父目录 0700。
func (s *settingsStore) save(value runtimeSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	value.Algorithms = model.NormalizeAlgorithm(value.Algorithms)
	data, err := json.MarshalIndent(value, "", "  ")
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
