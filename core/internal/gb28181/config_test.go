package gb28181

import (
	"bytes"
	"strings"
	"testing"

	"camera-hub/internal/model"
)

// validTestConfig 返回一份通过 fail-closed 校验的配置。
func validTestConfig() model.GB28181Config {
	return model.NormalizeGB28181(model.GB28181Config{
		Enabled:            true,
		SIPListen:          ":5060",
		ServerID:           "34020000002000000001",
		Realm:              "3402000000",
		Password:           "unit-test-secret",
		MediaTransport:     "udp",
		PortRange:          "30000-30050",
		StreamSourceListen: "127.0.0.1:19850",
		StrictAuth:         true,
	})
}

// TestValidateConfigFailClosed 验证启用时缺少认证密钥或非环回源会被拒绝。
func TestValidateConfigFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*model.GB28181Config)
		want   string
	}{
		{"无密码", func(c *model.GB28181Config) { c.Password = "" }, "认证密钥"},
		{"占位密码", func(c *model.GB28181Config) { c.Password = "<PASSWORD>" }, "占位符"},
		{"平台编号位数错误", func(c *model.GB28181Config) { c.ServerID = "123" }, "20 位"},
		{"平台编号含字母", func(c *model.GB28181Config) { c.ServerID = strings.Repeat("a", 20) }, "数字"},
		{"非法传输", func(c *model.GB28181Config) { c.MediaTransport = "http" }, "media_transport"},
		{"信令端口缺失", func(c *model.GB28181Config) { c.SIPListen = ":0" }, "sip_listen"},
		{"无效信令地址", func(c *model.GB28181Config) { c.SIPListen = "invalid:5060" }, "sip_listen"},
		{"非环回源", func(c *model.GB28181Config) { c.StreamSourceListen = "0.0.0.0:19850" }, "环回"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validTestConfig()
			tc.mutate(&cfg)
			err := validateConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("期望错误包含 %q，实际 %v", tc.want, err)
			}
		})
	}
	if err := validateConfig(validTestConfig()); err != nil {
		t.Fatalf("合法配置不应报错: %v", err)
	}
}

// TestParsePortRange 验证 RTP 端口池解析。
func TestParsePortRange(t *testing.T) {
	lo, hi, err := parsePortRange("30000-30050")
	if err != nil || lo != 30000 || hi != 30050 {
		t.Fatalf("端口范围解析错误: %d-%d %v", lo, hi, err)
	}
	lo, hi, err = parsePortRange("40000")
	if err != nil || lo != 40000 || hi != 40000 {
		t.Fatalf("单端口解析错误: %d-%d %v", lo, hi, err)
	}
	for _, value := range []string{"", "abc-1", "1-abc", "0-10", "70000", "30050-30000"} {
		if _, _, err := parsePortRange(value); err == nil {
			t.Fatalf("非法端口范围 %q 应报错", value)
		}
	}
}

// TestAnnexB 验证 NALU 列表被正确拼成 Annex-B 字节流。
func TestAnnexB(t *testing.T) {
	got := annexB([][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}})
	want := []byte{0, 0, 0, 1, 0x67, 0x42, 0, 0, 0, 1, 0x68, 0xce, 0, 0, 0, 1, 0x65, 0x88}
	if !bytes.Equal(got, want) {
		t.Fatalf("Annex-B 拼接错误: got %x want %x", got, want)
	}
	if len(annexB(nil)) != 0 {
		t.Fatal("空 NALU 列表应产生空字节流")
	}
}
