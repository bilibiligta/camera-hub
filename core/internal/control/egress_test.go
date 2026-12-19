package control

import (
	"context"
	"testing"
)

// TestEgressRejectsNonAllowlistedAddress 验证 SEC-PRIV-02：出站默认拒绝。
// 使用 RFC 5737 文档保留地址段，不涉及任何真实网络地址。
func TestEgressRejectsNonAllowlistedAddress(t *testing.T) {
	dialer, err := NewEgressDialer(nil)
	if err != nil {
		t.Fatalf("构造白名单 dialer 失败: %v", err)
	}
	_, err = dialer(context.Background(), "tcp", "203.0.113.10:1883")
	if err == nil {
		t.Fatal("非白名单地址必须被拒绝")
	}
}

// TestEgressRejectsPlaceholderAllowlist 验证未替换的占位符不会被当成合法白名单条目。
func TestEgressPlaceholderIgnored(t *testing.T) {
	dialer, err := NewEgressDialer([]string{"<EXTRA_CIDR_OR_IP>"})
	if err != nil {
		t.Fatalf("占位符应被忽略而不是报错: %v", err)
	}
	if dialer == nil {
		t.Fatal("应返回可用的 dialer")
	}
}
