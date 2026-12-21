package protocol

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

// 仅显式选择的局域网设备。测试不读写配置，不向设备发控制命令，不记录地址和响应正文。
func TestLANReadOnly(t *testing.T) {
	host := os.Getenv("CAMERA_HUB_TEST_ONVIF_HOST")
	gb := os.Getenv("CAMERA_HUB_TEST_GB_HOST")
	if host == "" && gb == "" {
		t.Skip("未指定局域网验收设备")
	}
	for _, target := range []struct{ name, host string }{{"ONVIF", host}, {"GB", gb}} {
		if target.host == "" {
			continue
		}
		t.Run(target.name, func(t *testing.T) {
			ip := net.ParseIP(target.host)
			if ip == nil || !ip.IsPrivate() || ip.To4() == nil {
				t.Fatal("须指定局域网 IPv4 地址")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			t.Run("RTSP", func(t *testing.T) {
				c, err := net.DialTimeout("tcp4", net.JoinHostPort(target.host, "554"), 4*time.Second)
				if err != nil {
					t.Fatal("RTSP 不可达")
				}
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(4 * time.Second))
				_, err = fmt.Fprintf(c, "OPTIONS rtsp://%s/ RTSP/1.0\r\nCSeq: 1\r\n\r\n", target.host)
				if err != nil {
					t.Fatal("无法发送 RTSP 请求")
				}
				status, err := bufio.NewReader(c).ReadString('\n')
				if err != nil || !strings.HasPrefix(status, "RTSP/1.0 200") {
					t.Fatal("未收到 RTSP OPTIONS 成功响应")
				}
			})
			if target.name == "GB" {
				t.Log("RTSP 检查不证明 SIP 已注册，须另行核对平台目录和 RTP")
				return
			}
			client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
			a := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: target.host, Username: os.Getenv("CAMERA_HUB_TEST_ONVIF_USER"), Password: os.Getenv("CAMERA_HUB_TEST_ONVIF_PASSWORD")}, client, nil)
			services, err := a.resolveServices(ctx)
			if err != nil {
				t.Fatal("无法完成 ONVIF 服务发现")
			}
			t.Logf("发现独立服务 media=%t ptz=%t events=%t", services.media != a.endpoint.String(), services.ptz != a.endpoint.String(), services.events != a.endpoint.String())
			_, err = a.SourceURL(ctx)
			if errors.Is(err, model.ErrInvalidCredentials) && a.username == "" {
				t.Skip("设备要求 ONVIF 认证，未验证媒体地址")
			}
			if err != nil {
				t.Fatal("无法取得媒体地址，请检查设备权限与媒体配置")
			}
		})
	}
}
