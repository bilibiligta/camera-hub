package api

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"camera-hub/internal/model"
)

// TestTokenFilePermission0600 验证 SEC-PRIV-01：令牌文件不以宽松权限落盘。
func TestTokenFilePermission0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 文件系统不支持 Unix 权限位语义")
	}
	path := filepath.Join(t.TempDir(), "tokens.json")
	auth, err := NewAuthenticator(model.AuthConfig{TokenFile: path})
	if err != nil {
		t.Fatalf("构造鉴权器失败: %v", err)
	}
	if err := auth.Setup("0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("设置管理员令牌失败: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("令牌文件未写入: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("令牌文件权限必须为 0600，实际: %v", info.Mode().Perm())
	}
}

// TestTokenFilePlaceholderFallback 验证 MED-02 修复：<...> 占位符回退安全默认文件名。
func TestTokenFilePlaceholderFallback(t *testing.T) {
	auth, err := NewAuthenticator(model.AuthConfig{TokenFile: "<TOKEN_FILE_PATH>"})
	if err != nil {
		t.Fatalf("构造鉴权器失败: %v", err)
	}
	if auth.tokenFile != "auth_tokens.json" {
		t.Fatalf("占位符应回退到 auth_tokens.json，实际: %s", auth.tokenFile)
	}
}

// TestFirstRunRequiresSetup 验证首次启动无默认口令。
func TestFirstRunRequiresSetup(t *testing.T) {
	auth, err := NewAuthenticator(model.AuthConfig{TokenFile: filepath.Join(t.TempDir(), "tokens.json")})
	if err != nil {
		t.Fatalf("构造鉴权器失败: %v", err)
	}
	if !auth.FirstRun() {
		t.Fatal("无令牌时必须处于首次启动流程")
	}
	if err := auth.Setup("short"); err == nil {
		t.Fatal("短口令应被拒绝")
	}
}
