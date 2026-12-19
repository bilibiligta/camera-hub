package model

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDefaultGB28181Disabled 验证国标平台端默认关闭，且密码没有默认值。
func TestDefaultGB28181Disabled(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.GB28181.Enabled {
		t.Fatal("GB28181 默认必须关闭")
	}
	if cfg.GB28181.Password != "" {
		t.Fatal("GB28181 密码不得有默认值")
	}
	if cfg.GB28181.SIPListen != ":5060" || cfg.GB28181.ServerID != "34020000002000000001" {
		t.Fatalf("GB28181 默认监听/编号不符: %+v", cfg.GB28181)
	}
	if !cfg.GB28181.StrictAuth {
		t.Fatal("GB28181 默认必须 fail-closed")
	}
}

// TestLoadGB28181EnvPriority 验证老用户 config.yaml 没有国标段时环境变量仍可启用。
func TestLoadGB28181EnvPriority(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yaml := `server:
  listen: "127.0.0.1:0"
gb28181:
  enabled: false
  server_id: "34020000009999999999"
  realm: "from-file"
  password: "${CAMERA_HUB_GB28181_PASSWORD}"
  strict_auth: false
  media_transport: "tcp-active"
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAMERA_HUB_GB28181_ENABLED", "true")
	t.Setenv("CAMERA_HUB_GB28181_SERVER_ID", "34020000002000000001")
	t.Setenv("CAMERA_HUB_GB28181_REALM", "from-env")
	t.Setenv("CAMERA_HUB_GB28181_PASSWORD", "env-only-secret")
	t.Setenv("CAMERA_HUB_GB28181_STRICT_AUTH", "true")
	t.Setenv("CAMERA_HUB_GB28181_MEDIA_TRANSPORT", "udp")

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.GB28181.Enabled {
		t.Fatal("环境变量 ENABLED 应覆盖文件里的 false")
	}
	if cfg.GB28181.ServerID != "34020000002000000001" || cfg.GB28181.Realm != "from-env" {
		t.Fatalf("环境变量未覆盖文件值: %+v", cfg.GB28181)
	}
	if cfg.GB28181.Password != "env-only-secret" {
		t.Fatalf("密码应来自环境变量: %+v", cfg.GB28181)
	}
	if !cfg.GB28181.StrictAuth || cfg.GB28181.MediaTransport != "udp" {
		t.Fatalf("布尔/字符串环境变量未生效: %+v", cfg.GB28181)
	}
}

// TestLoadGB28181WithoutSection 验证没有国标段时保持默认关闭。
func TestLoadGB28181WithoutSection(t *testing.T) {
	// 清空外部可能注入的国标环境变量，确保测试的是"无配置"默认态。
	for _, key := range []string{
		"ENABLED", "SERVER_ID", "REALM", "PASSWORD", "MEDIA_TRANSPORT",
		"PORT_RANGE", "STRICT_AUTH", "SIP_LISTEN", "STREAM_SOURCE_LISTEN",
		"AUTO_PLAY_ON_REGISTER",
	} {
		t.Setenv(GB28181EnvPrefix+key, "")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("server:\n  listen: \"127.0.0.1:0\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GB28181.Enabled || cfg.GB28181.Password != "" {
		t.Fatalf("无国标段时必须保持默认关闭: %+v", cfg.GB28181)
	}
}
