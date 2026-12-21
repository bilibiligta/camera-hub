package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"camera-hub/internal/model"
)

func TestTalkProtocolLifecycle(t *testing.T) {
	for _, protocol := range []string{"rtsp", "onvif"} {
		t.Run(protocol, func(t *testing.T) {
			server, auth, dir := newTestServer(t)
			header := adminHeader(t, auth)
			const collection = "/api/v1/devices"
			const item = collection + "/sample"
			// 使用停用的模拟设备，仅检查 API 及本机持久化。
			base := `{"id":"sample","protocol":"` + protocol + `","enabled":false,"capabilities":{"talk":true}`
			create := base + `,"rtsp_url":"rtsp://sample.invalid/live","onvif_endpoint":"http://sample.invalid/onvif/device_service","password":"synthetic-only"}`
			if rec := doRequest(t, server, http.MethodPost, collection, header, create); rec.Code != http.StatusCreated {
				t.Fatalf("添加设备失败: %d", rec.Code)
			}
			check := func(want string) {
				t.Helper()
				for _, url := range []string{collection, item} {
					rec := doRequest(t, server, http.MethodGet, url, header, "")
					if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "synthetic-only") ||
						strings.Contains(rec.Body.String(), "sample.invalid") {
						t.Fatalf("查询 %s 失败或泄露接入参数", url)
					}
					var devices []struct {
						TalkProtocol string `json:"talk_protocol"`
					}
					body := rec.Body.String()
					if url == item {
						body = "[" + body + "]"
					}
					if err := json.Unmarshal([]byte(body), &devices); err != nil || len(devices) != 1 || devices[0].TalkProtocol != want {
						t.Fatalf("%s 未返回预期对讲协议 %q", url, want)
					}
				}
				configs, err := server.hub.deviceStore.load()
				if err != nil || len(configs) != 1 || configs[0].TalkProtocol != want || configs[0].Password != "synthetic-only" {
					t.Fatalf("对讲选项未正确保存或原凭据未保留: %v", err)
				}
			}
			update := func(fields string) {
				t.Helper()
				if rec := doRequest(t, server, http.MethodPut, item, header, base+fields+"}"); rec.Code != http.StatusOK {
					t.Fatalf("修改对讲选项失败: %d", rec.Code)
				}
			}
			check("rtsp")
			update(`,"talk_protocol":"multitrans"`)
			check("multitrans")
			update(`,"name":"renamed"`)
			check("multitrans")

			cfg := model.DefaultConfig()
			cfg.DevicesFile = filepath.Join(dir, "devices.json")
			cfg.SettingsFile = filepath.Join(dir, "settings.json")
			cfg.Go2RTC.APIURL = ""
			data, err := os.ReadFile(cfg.DevicesFile)
			if err != nil || !bytes.Contains(data, []byte(`"talk_protocol": "multitrans"`)) {
				t.Fatal("持久化文件的 talk_protocol 字段缺失")
			}
			hub, err := NewHub(cfg, NoopPublisher{})
			if err != nil {
				t.Fatal(err)
			}
			server = NewServer(hub, auth, "")
			check("multitrans")

			for _, value := range []string{`"unexpected-value"`, `"MULTITRANS"`, `"rtsp:example"`, `true`, `null`, `[]`, `{}`, `42`} {
				rec := doRequest(t, server, http.MethodPut, item, header, base+`,"talk_protocol":`+value+"}")
				if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "unexpected-value") {
					t.Fatalf("错误的 talk_protocol 应返回 400 且不回显输入，实际状态码为 %d", rec.Code)
				}
			}
			after, err := os.ReadFile(cfg.DevicesFile)
			if err != nil || !bytes.Equal(data, after) {
				t.Fatal("非法更新改变了原设备文件")
			}
			check("multitrans")
			update(`,"talk_protocol":""`)
			check("rtsp")
			update(`,"talk_protocol":"multitrans"`)
			update(`,"talk_protocol":"rtsp"`)
			check("rtsp")
		})
	}
}

func TestTalkProtocolCreateValidation(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)
	const url = "/api/v1/devices"
	for _, p := range []string{"xm", "xiaomi", "gb28181"} {
		for _, option := range []string{"rtsp", "multitrans"} {
			body := `{"id":"sample","protocol":"` + p + `","talk_protocol":"` + option + `"}`
			if rec := doRequest(t, server, http.MethodPost, url, header, body); rec.Code != http.StatusBadRequest {
				t.Fatalf("%s 不应接受 %s, 实际状态码为 %d", p, option, rec.Code)
			}
		}
	}
	if len(server.hub.Devices()) != 0 {
		t.Fatal("无效设备不应被创建")
	}
	rec := doRequest(t, server, http.MethodPost, url, header, `{"id":"sample","protocol":"onvif","talk_protocol":"multitrans"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("创建时选择 multitrans 失败: %d", rec.Code)
	}
	device, err := server.hub.Device("sample")
	if err != nil || device.TalkProtocol != "multitrans" {
		t.Fatal("创建时的对讲选项未生效")
	}
}

func TestTalkProtocolStoredConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := model.DefaultConfig()
	cfg.DevicesFile = filepath.Join(dir, "devices.json")
	cfg.SettingsFile = filepath.Join(dir, "settings.json")
	for _, tc := range []struct{ data, want string }{
		{`[{"ID":"sample","Protocol":"rtsp"}]`, "rtsp"},
		{`[{"ID":"sample","Protocol":"onvif","talk_protocol":"multitrans"}]`, "multitrans"},
		{`[{"ID":"sample","Protocol":"xm","talk_protocol":"multitrans"}]`, ""},
		{`[{"ID":"sample","Protocol":"rtsp","talk_protocol":"unknown-value"}]`, ""},
	} {
		if err := os.WriteFile(cfg.DevicesFile, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		hub, err := NewHub(cfg, NoopPublisher{})
		if tc.want == "" {
			if !errors.Is(err, model.ErrUnsupported) || strings.Contains(err.Error(), "unknown-value") {
				t.Fatalf("持久化对讲选项校验失败: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if hub.configs["sample"].TalkProtocol != tc.want {
			t.Fatalf("旧设备加载后的 对讲协议应为 %q", tc.want)
		}
	}
}
