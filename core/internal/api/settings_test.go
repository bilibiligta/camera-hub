package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"camera-hub/internal/model"
)

// TestSettingsRecordingPath 验证录像路径可读写、持久化并即时更新录像根路径。
func TestSettingsRecordingPath(t *testing.T) {
	server, auth, dir := newTestServer(t)
	header := adminHeader(t, auth)

	rec := doRequest(t, server, http.MethodGet, "/api/v1/settings", header, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings 失败: %d", rec.Code)
	}
	var settings map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &settings); err != nil {
		t.Fatalf("解析设置失败: %v", err)
	}
	if _, ok := settings["recording_path"]; !ok {
		t.Fatal("GET /settings 缺少 recording_path")
	}

	newPath := filepath.Join(dir, "new_recordings")
	body := `{"record":{"days":14,"max_gb":50},"recording_path":` + mustJSON(newPath) + `}`
	rec = doRequest(t, server, http.MethodPost, "/api/v1/settings", header, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /settings 失败: %d %s", rec.Code, rec.Body.String())
	}
	if server.hub.RecordDir() != newPath {
		t.Fatalf("录像根路径未更新: %q", server.hub.RecordDir())
	}
	if server.hub.RecordMaxGB() != 50 {
		t.Fatalf("录像容量未更新: %d", server.hub.RecordMaxGB())
	}

	// 重启 Hub 后从本地文件恢复。
	cfg := model.DefaultConfig()
	cfg.DevicesFile = filepath.Join(dir, "devices.json")
	cfg.SettingsFile = filepath.Join(dir, "settings.json")
	hub2, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatalf("重建 Hub 失败: %v", err)
	}
	defer hub2.Close()
	if hub2.RecordDir() != newPath {
		t.Fatalf("重启后录像路径未恢复: %q", hub2.RecordDir())
	}
}

// TestAlgorithmConfig 验证算法配置扩展字段、action 仅允许 notify、持久化。
func TestAlgorithmConfig(t *testing.T) {
	server, auth, dir := newTestServer(t)
	header := adminHeader(t, auth)

	// 默认配置：仅提醒。
	rec := doRequest(t, server, http.MethodGet, "/api/v1/algorithms", header, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /algorithms 失败: %d", rec.Code)
	}
	var view map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("解析算法配置失败: %v", err)
	}
	if view["action"] != "notify" || view["enabled"] != false {
		t.Fatalf("默认算法配置异常: %+v", view)
	}

	// 拒绝执行器动作。
	badBody := `{"enabled":true,"model":"x","confidence":0.8,"action":"ptz"}`
	if rec := doRequest(t, server, http.MethodPost, "/api/v1/algorithms", header, badBody); rec.Code != http.StatusBadRequest {
		t.Fatalf("非 notify 动作应 400，实际 %d", rec.Code)
	}

	// 合法配置。
	goodBody := `{"enabled":true,"model":"local-motion","confidence":0.8,"action":"notify"}`
	rec = doRequest(t, server, http.MethodPost, "/api/v1/algorithms", header, goodBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /algorithms 失败: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("解析算法配置失败: %v", err)
	}
	if view["enabled"] != true || view["model"] != "local-motion" || view["action"] != "notify" {
		t.Fatalf("算法配置未生效: %+v", view)
	}

	// 重启后恢复，且非法 action 被归一化回 notify。
	cfg := model.DefaultConfig()
	cfg.DevicesFile = filepath.Join(dir, "devices.json")
	cfg.SettingsFile = filepath.Join(dir, "settings.json")
	hub2, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatalf("重建 Hub 失败: %v", err)
	}
	defer hub2.Close()
	restored := hub2.AlgorithmSettings()
	if restored["enabled"] != true || restored["model"] != "local-motion" || restored["action"] != "notify" {
		t.Fatalf("重启后算法配置未恢复: %+v", restored)
	}
}

func TestAlgorithmConfigAcceptsParallelModels(t *testing.T) {
	server, auth, _ := newTestServer(t)
	defer server.hub.Close()
	header := adminHeader(t, auth)
	rec := doRequest(t, server, http.MethodPost, "/api/v1/algorithms", header,
		`{"enabled":true,"model":"local-motion, local-sound,local-motion","confidence":0.8,"action":"notify"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("parallel algorithm config failed: %d %s", rec.Code, rec.Body.String())
	}
	var view map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view["model"] != "local-motion,local-sound" {
		t.Fatalf("parallel models were not normalized: %#v", view["model"])
	}
}

func mustJSON(value string) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}
