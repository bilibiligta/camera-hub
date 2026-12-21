package api

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

// 测试专用口令，非任何真实凭据。
const testPassword = "TestOnly-Passphrase-2026"

func newTestAuth(t *testing.T) (*Authenticator, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "auth_users.json")
	auth, err := NewAuthenticator(model.AuthConfig{UserFile: path, PBKDF2Iterations: 1000})
	if err != nil {
		t.Fatalf("构造鉴权器失败: %v", err)
	}
	return auth, path
}

// TestSetupAdminAccount 验证首启强制设置、弱口令拒绝、设置后关闭 setup。
func TestSetupAdminAccount(t *testing.T) {
	auth, path := newTestAuth(t)
	if !auth.FirstRun() {
		t.Fatal("空账号文件必须处于首启状态")
	}
	if err := auth.Setup("admin", "short"); err == nil {
		t.Fatal("短密码应被拒绝")
	}
	if err := auth.Setup("admin", "password"); err == nil {
		t.Fatal("弱口令应被拒绝")
	}
	if err := auth.Setup("admin", "admin"); err == nil {
		t.Fatal("等于用户名/过短的口令应被拒绝")
	}
	if err := auth.Setup("admin", testPassword); err != nil {
		t.Fatalf("设置管理员账号失败: %v", err)
	}
	if auth.FirstRun() {
		t.Fatal("设置后 FirstRun 应为 false")
	}
	if err := auth.Setup("other", testPassword); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("重复 setup 应拒绝，实际: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("账号文件未写入: %v", err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("账号文件权限必须为 0600，实际: %v", info.Mode().Perm())
		}
	}
}

// TestAccountFileNoPlaintext 验证密码不明文落盘、摘要为标准 PBKDF2 格式。
func TestAccountFileNoPlaintext(t *testing.T) {
	auth, path := newTestAuth(t)
	if err := auth.Setup("admin", testPassword); err != nil {
		t.Fatalf("设置管理员账号失败: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取账号文件失败: %v", err)
	}
	if strings.Contains(string(data), testPassword) {
		t.Fatal("账号文件出现明文密码")
	}
	if !strings.Contains(string(data), "pbkdf2-sha256$") {
		t.Fatal("密码摘要不是 pbkdf2-sha256 格式")
	}
}

// TestPBKDF2Deterministic 验证派生函数确定性与盐敏感性。
func TestPBKDF2Deterministic(t *testing.T) {
	salt := []byte("0123456789abcdef")
	first := derivePassword(testPassword, salt, 1000)
	second := derivePassword(testPassword, salt, 1000)
	if !bytes.Equal(first, second) {
		t.Fatal("相同输入应产生相同摘要")
	}
	if len(first) != 32 {
		t.Fatalf("摘要长度应为 32 字节，实际 %d", len(first))
	}
	if bytes.Equal(first, derivePassword("WrongPassphrase123", salt, 1000)) {
		t.Fatal("不同密码不应产生相同摘要")
	}
	if bytes.Equal(first, derivePassword(testPassword, []byte("fedcba9876543210"), 1000)) {
		t.Fatal("不同盐不应产生相同摘要")
	}
}

// TestLoginAndSession 验证正确凭据签发会话、登出立即失效。
func TestLoginAndSession(t *testing.T) {
	auth, _ := newTestAuth(t)
	if err := auth.Setup("admin", testPassword); err != nil {
		t.Fatalf("设置管理员账号失败: %v", err)
	}
	token, userID, role, err := auth.Login("admin", testPassword)
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}
	if token == "" || userID != "admin" || role != model.RoleAdmin {
		t.Fatalf("登录返回异常: token=%q user=%q role=%q", token, userID, role)
	}
	if _, gotRole, err := auth.Authenticate("Bearer " + token); err != nil || gotRole != model.RoleAdmin {
		t.Fatalf("会话校验失败: role=%q err=%v", gotRole, err)
	}
	if err := auth.Logout("Bearer " + token); err != nil {
		t.Fatalf("登出失败: %v", err)
	}
	if _, _, err := auth.Authenticate("Bearer " + token); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatalf("登出后会话应失效，实际: %v", err)
	}
}

// TestLoginUnifiedError 验证用户名不存在与密码错误返回统一错误，防枚举。
func TestLoginUnifiedError(t *testing.T) {
	auth, _ := newTestAuth(t)
	if err := auth.Setup("admin", testPassword); err != nil {
		t.Fatalf("设置管理员账号失败: %v", err)
	}
	_, _, _, wrongPass := auth.Login("admin", "WrongPassphrase123")
	_, _, _, wrongUser := auth.Login("nobody", testPassword)
	if !errors.Is(wrongPass, model.ErrInvalidCredentials) || !errors.Is(wrongUser, model.ErrInvalidCredentials) {
		t.Fatalf("错误文案应统一，实际 pass=%v user=%v", wrongPass, wrongUser)
	}
}

// TestLoginLockout 验证连续 5 次失败锁定 5 分钟。
func TestLoginLockout(t *testing.T) {
	auth, _ := newTestAuth(t)
	if err := auth.Setup("admin", testPassword); err != nil {
		t.Fatalf("设置管理员账号失败: %v", err)
	}
	for i := 0; i < 5; i++ {
		if _, _, _, err := auth.Login("admin", "WrongPassphrase123"); !errors.Is(err, model.ErrInvalidCredentials) {
			t.Fatalf("第 %d 次失败应返回统一错误，实际: %v", i+1, err)
		}
	}
	// 锁定期内即使密码正确也被拒绝。
	if _, _, _, err := auth.Login("admin", testPassword); !errors.Is(err, model.ErrAccountLocked) {
		t.Fatalf("锁定后应返回 ErrAccountLocked，实际: %v", err)
	}
}

// TestSessionAbsoluteAndIdleTimeout 验证绝对超时与空闲超时均使会话失效。
func TestSessionAbsoluteAndIdleTimeout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		expire bool
	}{
		{name: "absolute", expire: true},
		{name: "idle", expire: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, _ := newTestAuth(t)
			if err := auth.Setup("admin", testPassword); err != nil {
				t.Fatalf("设置管理员账号失败: %v", err)
			}
			token, _, _, err := auth.Login("admin", testPassword)
			if err != nil {
				t.Fatalf("登录失败: %v", err)
			}
			auth.mu.Lock()
			session := auth.sessions[sessionKey(token)]
			if tc.expire {
				session.ExpiresAt = time.Now().Add(-time.Second)
			} else {
				session.LastUsedAt = time.Now().Add(-31 * time.Minute)
			}
			auth.sessions[sessionKey(token)] = session
			auth.mu.Unlock()
			if _, _, err := auth.Authenticate("Bearer " + token); !errors.Is(err, model.ErrUnauthorized) {
				t.Fatalf("超时会话应失效，实际: %v", err)
			}
		})
	}
}

func TestPersistOnlyAdminAndSessionDigests(t *testing.T) {
	t.Setenv("CAMERA_HUB_EVENT_PASSWORD", testPassword)
	a, path := newTestAuth(t)
	if err := a.Setup("admin", testPassword); err != nil {
		t.Fatal(err)
	}
	session, _, _, err := a.Login("admin", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	other, _, _, err := a.Login("event", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || bytes.Contains(b, []byte(session)) || bytes.Contains(b, []byte(other)) || bytes.Contains(b, []byte("event")) || !bytes.Contains(b, []byte(sessionKey(session))) {
		t.Fatal("unexpected session persistence")
	}
	t.Setenv("CAMERA_HUB_EVENT_PASSWORD", "")
	// 以旧版本的会话格式验证升级并保留管理员登录。
	if err := os.WriteFile(path, bytes.ReplaceAll(b, []byte(sessionKey(session)), []byte(session)), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := NewAuthenticator(model.AuthConfig{UserFile: path, PBKDF2Iterations: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := next.Authenticate("Bearer " + session); err != nil {
		t.Fatal(err)
	}
	if _, _, err := next.Authenticate("Bearer " + other); err == nil {
		t.Fatal("environment-derived session survived restart")
	}
	if _, _, _, err := next.Login("event", testPassword); err == nil {
		t.Fatal("environment account persisted")
	}
	b, err = os.ReadFile(path)
	if err != nil || bytes.Contains(b, []byte(session)) {
		t.Fatal("migration did not remove plaintext session")
	}
	if !next.sessionActive("Bearer " + session) {
		t.Fatal("valid event stream rejected")
	}
	if err := next.Logout("Bearer " + session); err != nil || next.sessionActive("Bearer "+session) {
		t.Fatal("event stream survived logout")
	}
}
