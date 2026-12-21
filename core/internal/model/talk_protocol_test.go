package model

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDeviceTalkProtocol(t *testing.T) {
	for _, tc := range []struct {
		protocol string
		input    string
		want     string
		reject   bool
	}{
		{"rtsp", "", "rtsp", false},
		{"onvif", `""`, "rtsp", false},
		{"rtsp", "multitrans", "multitrans", false},
		{"onvif", "multitrans", "multitrans", false},
		{"onvif", "rtsp", "rtsp", false},
		{"xm", "", "", false},
		{"xiaomi", "", "", false},
		{"gb28181", "", "", false},
		{"xm", "rtsp", "", true},
		{"xiaomi", "multitrans", "", true},
		{"gb28181", "multitrans", "", true},
		{"onvif", "unknown-value", "", true},
		{"rtsp", "true", "", true},
		{"rtsp", "12", "", true},
	} {
		t.Run(tc.protocol+"/"+tc.input, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			content := "devices:\n  - id: sample\n    protocol: " + tc.protocol + "\n"
			if tc.input != "" {
				content += "    talk_protocol: " + tc.input + "\n"
			}
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig(path)
			if tc.reject {
				if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "talk_protocol") || strings.Contains(err.Error(), "unknown-value") {
					t.Fatalf("对讲协议错误未正确处理: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Devices) != 1 || cfg.Devices[0].TalkProtocol != tc.want {
				t.Fatalf("期望 talk_protocol=%q", tc.want)
			}
		})
	}
}
