package diagnostics

import (
	"regexp"
	"strings"
)

// Return constants, never substrings of an untrusted backing buffer.
func areaName(area string) string {
	area = strings.TrimSpace(area)
	for _, name := range [...]string{"gb28181", "onvif", "rtsp", "xm", "xiaomi", "talk", "broadcast", "events", "webrtc", "record", "media", "analysis"} {
		if area == name {
			return name
		}
	}
	return "system"
}

func Record(area, level, message string) {
	e := Entry{Area: areaName(area), Level: "info", Error: summary(message)}
	switch strings.TrimSpace(level) {
	case "error":
		e.Level = "error"
	case "warn":
		e.Level = "warn"
	}
	Runtime.add(e)
}

// These are fixed stage descriptions used by the existing protocol adapters.
// A library error can start with device data or contain whole response bodies.
// Never retain a raw prefix, arbitrary reason phrase, identifier or packet.
var stages = []string{
	"国标广播 RTP 发送失败", "点对点对讲 RTP 发送失败",
	"语音广播 MESSAGE 未匹配到最终响应，也未收到音频 INVITE",
	"语音广播 MESSAGE 未收到最终 SIP 响应", "语音广播 MESSAGE 发送失败",
	"语音广播未收到音频 INVITE", "尝试 SIP 语音广播", "语音广播被取消",
	"设备有多个通道，无法使用语音广播", "停止语音广播失败", "语音广播已结束",
	"尝试 SIP 点对点音频会话", "SIP 点对点音频会话已建立", "SIP 点对点失败",
	"停止 SIP 对讲失败", "SIP 对讲已结束", "SIP 心跳超时，已标记离线",
	"RTP 源监听启动失败", "SIP 监听地址不可用", "SIP 服务启动失败", "GB28181 SIP 服务已启动",
	"PTZ panic recovered", "WriteTalkAudio panic recovered", "Talk panic recovered",
	"未找到对讲适配器", "未声明对讲能力", "对讲启动失败", "建立对讲后服务已停止",
	"音频写入失败", "建立对讲失败", "结束对讲失败", "不在线",
	"标准音频回传失败", "独立 RTSP 音频回传已建立", "独立 RTSP 音频回传失败",
	"本地媒体服务未配置", "本地媒体服务地址不允许用于对讲", "创建本地对讲音频通道失败",
	"准备对讲媒体失败", "go2rtc 建立对讲中继失败", "go2rtc 未连接到对讲音频源",
	"对讲前刷新媒体源失败", "小米对讲已建立", "小米对讲首次建立失败",
	"小米对讲重试刷新媒体源失败", "小米对讲重试失败", "小米对讲重试后已建立",
	"恢复广播任务失败", "扫描定时广播任务失败", "定时广播任务认领前复核未通过",
	"定时广播任务认领未生效", "写回定时广播任务结果失败", "定时广播任务",
	"历史事件文件关闭失败", "无法打开历史事件存储", "历史事件写入失败",
	"独立媒体后端协商失败", "无法注册视频流", "连接 go2rtc 失败",
	"读取 go2rtc SDP answer 失败", "go2rtc 返回空 SDP answer",
}

// Match only the leading status of a known diagnostic. Never search a body
// or a nested library error for something that resembles a protocol status.
var status = regexp.MustCompile(`^(?:(MESSAGE|INVITE|REGISTER|go2rtc) )?(SIP|HTTP|RTSP) ([1-6][0-9]{2})(?:$|[ ）),:])`)

func summary(message string) string {
	// Bound work even when a third-party library includes a large body.
	message = message[:min(len(message), 1024)]
	message, _, _ = strings.Cut(message, "\n")
	message, _, _ = strings.Cut(message, "\r")
	message = strings.TrimSpace(message)
	// Existing call sites put a device/channel identifier before the stage.
	if strings.HasPrefix(message, "设备 ") || strings.HasPrefix(message, "通道 ") {
		_, rest, _ := strings.Cut(message, " ")
		_, message, _ = strings.Cut(rest, " ")
	}
	if strings.HasPrefix(message, "SIP 点对点失败: 设备未返回音频端口") {
		return "INVITE 未返回音频端口"
	}
	for _, prefix := range [...]struct{ raw, stage string }{
		{"语音广播 MESSAGE 收到 ", "MESSAGE "},
		{"语音广播 MESSAGE 被设备拒绝（", "MESSAGE "},
		{"SIP 点对点失败: 设备拒绝音频邀请（", "INVITE "},
		{"go2rtc 对讲中继返回 ", "go2rtc "},
	} {
		if rest, ok := strings.CutPrefix(message, prefix.raw); ok {
			message = prefix.stage + rest
			break
		}
	}
	if m := status.FindStringSubmatch(message); m != nil {
		code := m[2] + " " + m[3]
		if m[1] != "" {
			return m[1] + " · " + code
		}
		if message == code+" Transport failure" {
			return code + " Transport failure"
		}
		return code
	}
	for _, stage := range stages {
		if strings.HasPrefix(message, stage) {
			return stage
		}
	}
	switch {
	case strings.HasPrefix(message, "失败"):
		return "失败（详情已隐藏）"
	case strings.Contains(message, "timeout"), strings.Contains(message, "deadline exceeded"), strings.Contains(message, "超时"):
		return "连接超时"
	case strings.Contains(message, "connection refused"):
		return "连接被拒绝"
	case strings.Contains(message, "connection reset"):
		return "连接已重置"
	case strings.Contains(message, "no such host"):
		return "主机名解析失败"
	case strings.Contains(message, "no usable audio"), strings.Contains(message, "未返回音频端口"):
		return "INVITE 未返回音频端口"
	default:
		return "详情已隐藏"
	}
}
