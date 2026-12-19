package api

// 嵌入令牌单元测试：覆盖生成/校验、IP 白名单、功能屏蔽、撤销、过期、持久化与安全边界。
// 全部使用 t.TempDir() 隔离文件，不触碰真实 /data 路径。

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// newTestEmbedManager 在临时目录构造令牌管理器。
func newTestEmbedManager(t *testing.T) (*EmbedTokenManager, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nested", "embed_tokens.json")
	m, err := NewEmbedTokenManager(path)
	if err != nil {
		t.Fatalf("构造令牌管理器失败: %v", err)
	}
	return m, path
}

// createTestToken 创建一枚测试令牌并返回明文。
func createTestToken(t *testing.T, m *EmbedTokenManager, features []string, ips []string, devices []string, ttl time.Duration) (string, string) {
	t.Helper()
	id, plain, err := m.Create("测试令牌", features, ips, devices, ttl)
	if err != nil {
		t.Fatalf("创建令牌失败: %v", err)
	}
	return id, plain
}

// TestEmbedTokenCreateAndValidate 验证令牌生成格式与基础校验。
func TestEmbedTokenCreateAndValidate(t *testing.T) {
	m, _ := newTestEmbedManager(t)
	id, plain := createTestToken(t, m,
		[]string{EmbedFeatureLive, EmbedFeaturePTZ},
		[]string{"127.0.0.1"}, []string{"cam-1"}, 0)

	if !strings.HasPrefix(id, "et-") {
		t.Fatalf("令牌 ID 前缀错误: %q", id)
	}
	if len(plain) != 64 {
		t.Fatalf("令牌明文应为 64 位 hex，实际 %d", len(plain))
	}
	if _, err := hex.DecodeString(plain); err != nil {
		t.Fatalf("令牌明文不是合法 hex: %v", err)
	}
	ok, err := m.ValidateEmbedToken(plain, "127.0.0.1", EmbedFeatureLive, "cam-1")
	if err != nil || !ok {
		t.Fatalf("合法令牌校验应通过: ok=%v err=%v", ok, err)
	}
	// 错误令牌、空令牌一律拒绝。
	for _, bad := range []string{"", "deadbeef", plain + "00"} {
		ok, _ := m.ValidateEmbedToken(bad, "127.0.0.1", EmbedFeatureLive, "cam-1")
		if ok {
			t.Fatalf("非法令牌 %q 不应通过", bad)
		}
	}
}

// TestEmbedTokenIPAllowlist 验证精确 IP、CIDR、非法来源 IP 的判定。
func TestEmbedTokenIPAllowlist(t *testing.T) {
	m, _ := newTestEmbedManager(t)
	_, plain := createTestToken(t, m,
		[]string{EmbedFeatureLive},
		[]string{"192.168.1.10", "10.0.0.0/8"}, nil, 0)

	cases := []struct {
		ip   string
		want bool
	}{
		{"192.168.1.10", true},
		{"192.168.1.11", false},
		{"10.1.2.3", true},   // CIDR 命中
		{"172.16.0.1", false}, // 不在任何网段
		{"not-an-ip", false},  // 非法来源 fail closed
		{"", false},
	}
	for _, tc := range cases {
		ok, _ := m.ValidateEmbedToken(plain, tc.ip, EmbedFeatureLive, "")
		if ok != tc.want {
			t.Errorf("IP %q: got %v, want %v", tc.ip, ok, tc.want)
		}
	}
}

// TestEmbedTokenFeatureGate 验证功能屏蔽：未授权功能一律拒绝，且不给"降级放行"。
func TestEmbedTokenFeatureGate(t *testing.T) {
	m, _ := newTestEmbedManager(t)
	_, plain := createTestToken(t, m,
		[]string{EmbedFeatureLive, EmbedFeatureRecord},
		[]string{"127.0.0.1"}, nil, 0)

	for feature, want := range map[string]bool{
		EmbedFeatureLive:   true,
		EmbedFeatureRecord: true,
		EmbedFeaturePTZ:    false,
		EmbedFeatureTalk:   false,
		EmbedFeatureAlarm:  false,
		EmbedFeatureAlgo:   false,
	} {
		ok, _ := m.ValidateEmbedToken(plain, "127.0.0.1", feature, "")
		if ok != want {
			t.Errorf("feature %q: got %v, want %v", feature, ok, want)
		}
	}
	// 内部 check 的"任一功能"语义：alarm/algo 任一命中即通过。
	result, _ := m.check(plain, "127.0.0.1", []string{EmbedFeatureAlarm, EmbedFeatureLive}, "")
	if result != embedCheckOK {
		t.Errorf("任一功能命中时应通过，实际 %v", result)
	}
}

// TestEmbedTokenDeviceScope 验证设备范围：空数组不限制，非空数组严格匹配。
func TestEmbedTokenDeviceScope(t *testing.T) {
	m, _ := newTestEmbedManager(t)
	_, scoped := createTestToken(t, m,
		[]string{EmbedFeatureLive}, []string{"127.0.0.1"}, []string{"cam-1", "cam-2"}, 0)
	_, unscoped := createTestToken(t, m,
		[]string{EmbedFeatureLive}, []string{"127.0.0.1"}, nil, 0)

	for _, tc := range []struct {
		token    string
		device   string
		want     bool
	}{
		{scoped, "cam-1", true},
		{scoped, "cam-2", true},
		{scoped, "cam-3", false},
		{scoped, "", true}, // 空设备 ID = 发现类接口，跳过单设备判定，由上层过滤结果
		{unscoped, "cam-3", true},
		{unscoped, "", true},
	} {
		ok, _ := m.ValidateEmbedToken(tc.token, "127.0.0.1", EmbedFeatureLive, tc.device)
		if ok != tc.want {
			t.Errorf("token=%s device=%q: got %v, want %v", plainPrefix(tc.token), tc.device, ok, tc.want)
		}
	}
}

// TestEmbedTokenRevoke 验证撤销立即失效。
func TestEmbedTokenRevoke(t *testing.T) {
	m, _ := newTestEmbedManager(t)
	id, plain := createTestToken(t, m,
		[]string{EmbedFeatureLive}, []string{"127.0.0.1"}, nil, 0)
	if err := m.Revoke(id); err != nil {
		t.Fatalf("撤销失败: %v", err)
	}
	ok, _ := m.ValidateEmbedToken(plain, "127.0.0.1", EmbedFeatureLive, "")
	if ok {
		t.Fatal("已撤销令牌仍通过校验")
	}
	// 重复撤销应返回错误（令牌不存在或已撤销的语义由实现决定，这里只要求不 panic）。
	_ = m.Revoke(id)
}

// TestEmbedTokenExpiry 验证过期令牌立即失效。
func TestEmbedTokenExpiry(t *testing.T) {
	m, _ := newTestEmbedManager(t)
	_, plain := createTestToken(t, m,
		[]string{EmbedFeatureLive}, []string{"127.0.0.1"}, nil, 5*time.Millisecond)
	// 未过期时应通过。
	ok, _ := m.ValidateEmbedToken(plain, "127.0.0.1", EmbedFeatureLive, "")
	if !ok {
		t.Fatal("刚创建的短期令牌应有效")
	}
	time.Sleep(15 * time.Millisecond)
	ok, _ = m.ValidateEmbedToken(plain, "127.0.0.1", EmbedFeatureLive, "")
	if ok {
		t.Fatal("过期令牌仍通过校验")
	}
}

// TestEmbedTokenPersistence 验证持久化：重启后仍有效、文件不含明文、权限 0600。
func TestEmbedTokenPersistence(t *testing.T) {
	m, path := newTestEmbedManager(t)
	id, plain := createTestToken(t, m,
		[]string{EmbedFeatureLive, EmbedFeaturePTZ},
		[]string{"192.168.0.0/16"}, []string{"cam-9"}, 24*time.Hour)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取令牌文件失败: %v", err)
	}
	if strings.Contains(string(data), plain) {
		t.Fatal("令牌文件不得包含明文令牌")
	}
	var stored embedTokenFile
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatalf("解析令牌文件失败: %v", err)
	}
	if len(stored.Tokens) != 1 || stored.Tokens[0].TokenHash == "" {
		t.Fatalf("落盘记录异常: %+v", stored.Tokens)
	}
	if strings.Contains(stored.Tokens[0].TokenHash, plain) {
		t.Fatal("摘要中不得包含明文")
	}

	// 模拟进程重启：从同一文件重建管理器，令牌仍应可用。
	reloaded, err := NewEmbedTokenManager(path)
	if err != nil {
		t.Fatalf("重载令牌管理器失败: %v", err)
	}
	ok, _ := reloaded.ValidateEmbedToken(plain, "192.168.1.5", EmbedFeaturePTZ, "cam-9")
	if !ok {
		t.Fatal("重启后令牌应仍有效")
	}
	// 列表视图不含摘要字段。
	views := reloaded.List()
	if len(views) != 1 || views[0].ID != id {
		t.Fatalf("列表视图异常: %+v", views)
	}
	viewJSON, _ := json.Marshal(views)
	if strings.Contains(string(viewJSON), "token_hash") || strings.Contains(string(viewJSON), plain) {
		t.Fatalf("列表视图泄露摘要或明文: %s", viewJSON)
	}

	// POSIX 平台校验文件权限；Windows 的 ACL 语义不同，跳过。
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0600 {
			t.Fatalf("令牌文件权限应为 0600，实际 %o", perm)
		}
	}
}

// TestEmbedTokenCreateValidation 验证非法创建参数一律拒绝（避免配置错误变成全放行）。
func TestEmbedTokenCreateValidation(t *testing.T) {
	m, _ := newTestEmbedManager(t)
	cases := []struct {
		label    string
		name     string
		features []string
		ips      []string
	}{
		{"空名称", "", []string{EmbedFeatureLive}, []string{"127.0.0.1"}},
		{"无功能", "令牌", nil, []string{"127.0.0.1"}},
		{"未知功能", "令牌", []string{"root"}, []string{"127.0.0.1"}},
		{"空白名单", "令牌", []string{EmbedFeatureLive}, nil},
		{"非法白名单", "令牌", []string{EmbedFeatureLive}, []string{"not-an-ip"}},
	}
	for _, tc := range cases {
		if _, _, err := m.Create(tc.name, tc.features, tc.ips, nil, 0); err == nil {
			t.Errorf("%s 应被拒绝", tc.label)
		}
	}
	// 重复功能/IP 应去重而非报错。
	id, plain, err := m.Create("去重测试",
		[]string{EmbedFeatureLive, EmbedFeatureLive},
		[]string{"127.0.0.1", "127.0.0.1"},
		[]string{"cam-1", "cam-1"}, 0)
	if err != nil {
		t.Fatalf("去重场景不应失败: %v", err)
	}
	_ = id
	ok, _ := m.ValidateEmbedToken(plain, "127.0.0.1", EmbedFeatureLive, "cam-1")
	if !ok {
		t.Fatal("去重后的令牌应有效")
	}
}

// plainPrefix 只用于测试错误信息，避免打印完整令牌。
func plainPrefix(s string) string {
	if len(s) > 6 {
		return s[:6] + "..."
	}
	return s
}
