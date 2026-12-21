package protocol

import (
	"strings"
	"testing"
)

// 只检查构造好的命令，不启动 FFmpeg 或连接媒体服务。
func TestXiaomiEncoderEnvironment(t *testing.T) {
	for _, key := range []string{"CAMERA_HUB_GB28181_PASSWORD", "CAMERA_HUB_XIAOMI_PASSWORD", "FFREPORT", "HTTP_PROXY", "UNRELATED_ENV"} {
		t.Setenv(key, "test-placeholder")
	}
	t.Setenv("LD_LIBRARY_PATH", "synthetic-libs")
	for _, codec := range []string{"pcma/16000", "opus/48000/2"} {
		session := &relaySession{ctx: t.Context(), codec: codec}
		cmd := session.xiaomiEncoderCommand()
		if cmd.Env == nil {
			t.Fatal("编码器不得继承完整环境")
		}
		found := false
		for _, item := range cmd.Env {
			key, value, _ := strings.Cut(item, "=")
			switch key {
			case "PATH", "SystemRoot", "WINDIR", "DYLD_LIBRARY_PATH":
			case "LD_LIBRARY_PATH":
				found = value == "synthetic-libs"
			default:
				t.Fatal("编码器环境包含未允许的字段")
			}
		}
		if !found || strings.Contains(strings.Join(cmd.Args, " "), "test-placeholder") {
			t.Fatal("编码器环境或命令参数不符合预期")
		}
	}
}
