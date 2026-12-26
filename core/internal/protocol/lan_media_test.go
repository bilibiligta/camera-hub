package protocol

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

// 只在显式授权的单台设备上运行。图像与声音直接解码丢弃，不写文件。
// 单独开启控制测试后，只下发停止和短暂的 G.711 静音，不改变云台位置或配置。
func TestLANONVIFMedia(t *testing.T) {
	if os.Getenv("CAMERA_HUB_TEST_LIVE_MEDIA") != "1" {
		t.Skip("未启用真机媒体验收")
	}
	host := os.Getenv("CAMERA_HUB_TEST_ONVIF_HOST")
	if ip := net.ParseIP(host); !ip.IsPrivate() || ip.To4() == nil {
		t.Fatal("须指定局域网 IPv4 地址")
	}
	client := lanTestClient(t, host)
	ctx, cancel := context.WithTimeout(t.Context(), 84*time.Second)
	defer cancel()
	talkProtocol := model.TalkProtocolRTSP
	if os.Getenv("CAMERA_HUB_TEST_MULTITRANS") == "1" {
		talkProtocol = model.TalkProtocolMultitrans
	}
	limit := NewTranscodeLimiter(1)
	a := newONVIFAdapter(model.DeviceConfig{TranscodeH264: true, ID: "lan-test", TalkProtocol: talkProtocol, ONVIFEndpoint: host, ONVIFLowPreview: os.Getenv("CAMERA_HUB_TEST_ONVIF_LOW_PREVIEW") == "1", ONVIFProfile: os.Getenv("CAMERA_HUB_TEST_ONVIF_PROFILE"), Username: os.Getenv("CAMERA_HUB_TEST_ONVIF_USER"), Password: os.Getenv("CAMERA_HUB_TEST_ONVIF_PASSWORD"), Capabilities: model.Capabilities{PTZ: true}}, nativeOptions{client: client, transcode: model.TranscodeConfig{Enabled: true}, limiter: limit})
	defer a.Close()
	if _, err := a.StreamURL(ctx); err != nil {
		t.Fatal("无法生成 ONVIF 本地预览入口")
	}
	services, err := a.resolveServices(ctx)
	if err != nil {
		t.Fatal("服务发现失败")
	}
	profile, err := a.profileToken(ctx, services.media)
	if err != nil {
		t.Fatal("缺少媒体配置")
	}
	t.Run("Resolution", func(t *testing.T) {
		data, err := a.soap(ctx, services.media, mediaNS+"/GetProfiles", `<trt:GetProfiles/>`)
		if err != nil {
			t.Fatal("读取分辨率失败")
		}
		s, err := a.profiles(ctx, services.media, true)
		if err != nil {
			t.Fatal("预览配置查询失败")
		}
		var mainArea, viewArea int64
		for _, v := range data.Profiles {
			if v.Token == profile {
				mainArea = v.area()
			}
			if v.Token == s.preview {
				viewArea = v.area()
			}
			if v.Video != nil {
				t.Logf("resolution=%dx%d selected=%t", v.Video.Width, v.Video.Height, profile == v.Token)
			}
		}
		if a.device.ONVIFLowPreview {
			t.Logf("separate profiles=%t", mainArea > viewArea && viewArea > 0)
			if mainArea <= viewArea || viewArea == 0 || s.preview == s.main {
				t.Fatal("本机未分离两路清晰度")
			}
		}
	})
	t.Run("Status", func(t *testing.T) {
		_, err := a.soap(ctx, services.ptz, ptzNS+"/GetStatus", "<tptz:GetStatus><tptz:ProfileToken>"+xmlEscape(profile)+"</tptz:ProfileToken></tptz:GetStatus>")
		if err != nil {
			t.Fatal("PTZ 状态不可用")
		}
	})
	t.Run("PullPoint", func(t *testing.T) {
		sub, err := a.soap(ctx, services.events, createPullPoint, `<tev:CreatePullPointSubscription><tev:InitialTerminationTime>PT60S</tev:InitialTerminationTime></tev:CreatePullPointSubscription>`)
		if err != nil {
			t.Fatal("订阅失败")
		}
		manager, err := a.deviceURL(sub.Reference, false)
		if err != nil {
			t.Fatal("订阅地址无效")
		}
		defer func() {
			stop, done := context.WithTimeout(context.Background(), 4*time.Second)
			defer done()
			if _, err := a.soap(stop, manager.String(), subscriptionManager+"UnsubscribeRequest", `<wsnt:Unsubscribe/>`, sub.Parameters.Items...); err != nil {
				t.Error("取消订阅未获确认")
			}
		}()
		if _, err := a.soap(ctx, manager.String(), pullMessages, pullBody, sub.Parameters.Items...); err != nil {
			t.Fatal("事件拉取失败")
		}
	})
	decode := func(t *testing.T, input string) {
		play, done := context.WithTimeout(ctx, 30*time.Second)
		defer done()
		// 音频常早于视频关键帧，按帧数及外层超时结束，不能按最早的音频时间戳提前截断。
		cmd := exec.CommandContext(play, "ffmpeg", "-nostdin", "-v", "error", "-rtsp_transport", "tcp", "-analyzeduration", "750000", "-probesize", "512000", "-threads", "2", "-i", input, "-frames:v", "10", "-frames:a", "200", "-map", "0:v:0", "-map", "0:a:0?", "-vf", "scale=64:36", "-f", "framecrc", "pipe:1")
		cmd.Env = xiaomiEncoderEnv()
		buf, err := cmd.Output()
		var video, audio int
		for _, line := range strings.Split(string(buf), "\n") {
			if strings.HasPrefix(line, "0,") {
				video++
			}
			if strings.HasPrefix(line, "1,") {
				audio++
			}
		}
		t.Logf("decoded video=%d audio=%d", video, audio)
		if err != nil || video == 0 || (os.Getenv("CAMERA_HUB_TEST_REQUIRE_AUDIO") == "1" && audio == 0) {
			t.Fatal("未能解码所需的音视频帧")
		}
	}
	t.Run("Original", func(t *testing.T) {
		main, err := a.MediaInput(ctx, "main")
		if err != nil {
			t.Fatal("native main input failed")
		}
		decode(t, main)
	})
	t.Run("Compatible", func(t *testing.T) {
		preview, err := a.open(ctx, "main", true)
		if err != nil {
			t.Fatal("native preview input failed")
		}
		if a.device.ONVIFLowPreview {
			main, err := a.MediaInput(ctx, "main")
			if err != nil || main == preview.LocalURL() {
				t.Fatal("independent low preview unavailable")
			}
		}
		decode(t, preview.LocalURL())
		answer, err := a.AnswerPreview(ctx, "main", nativeVideoOffer(t))
		if err != nil || !strings.Contains(string(answer), "H264/90000") || limit.Used() != 1 {
			t.Fatal("native H.264 preview conversion unavailable")
		}
	})
	if os.Getenv("CAMERA_HUB_TEST_LIVE_CONTROLS") != "1" {
		return
	}
	t.Run("Stop", func(t *testing.T) {
		if err := a.PTZ(ctx, model.PTZCommand{Direction: model.PTZStop}); err != nil {
			t.Fatal("停止指令未获确认")
		}
	})
	t.Run("SilentTalk", func(t *testing.T) {
		if err := a.Talk(ctx, true); err != nil {
			t.Fatal("设备未协商回传通道")
		}
		defer a.Talk(context.Background(), false)
		for range 6 {
			if err := a.WriteTalkAudio(ctx, bytes.Repeat([]byte{0xd5}, 320)); err != nil {
				t.Fatal("回传写入失败")
			}
			time.Sleep(40 * time.Millisecond)
		}
	})
}

// 单独验证国标设备的标准 RTSP 源，不能据此判定 SIP 已注册。
func TestLANSecondaryRTSP(t *testing.T) {
	if os.Getenv("CAMERA_HUB_TEST_LIVE_MEDIA") != "1" || os.Getenv("CAMERA_HUB_TEST_GB_HOST") == "" {
		t.Skip("未选择国标相机 RTSP 验收")
	}
	host := os.Getenv("CAMERA_HUB_TEST_GB_HOST")
	if ip := net.ParseIP(host); !ip.IsPrivate() || ip.To4() == nil {
		t.Fatal("须指定局域网 IPv4 地址")
	}
	client := lanTestClient(t, host)
	ctx, cancel := context.WithTimeout(t.Context(), 22*time.Second)
	defer cancel()
	a := newRTSPAdapter(model.DeviceConfig{ID: "lan-rtsp", RTSPURL: "rtsp://" + host + ":554/" + strings.TrimPrefix(os.Getenv("CAMERA_HUB_TEST_GB_RTSP_PATH"), "/"), Username: os.Getenv("CAMERA_HUB_TEST_GB_USER"), Password: os.Getenv("CAMERA_HUB_TEST_GB_PASSWORD")}, nativeOptions{client: client})
	defer a.Close()
	if _, err := a.StreamURL(ctx); err != nil {
		t.Fatal("无法生成 RTSP 本地预览入口")
	}
	input, err := a.MediaInput(ctx, "main")
	if err != nil {
		t.Fatal("native secondary input failed")
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-rtsp_transport", "tcp", "-analyzeduration", "750000", "-probesize", "512000", "-threads", "2", "-i", input, "-frames:v", "3", "-an", "-vf", "scale=64:36", "-f", "framecrc", "pipe:1")
	cmd.Env = xiaomiEncoderEnv()
	b, err := cmd.Output()
	if err != nil || bytes.Count(b, []byte("\n0,")) < 3 {
		t.Fatal("当前 RTSP 路径未取得可解码视频")
	}
}
