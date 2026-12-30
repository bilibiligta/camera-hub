package diagnostics

import (
	"context"
	"errors"
	"net"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"
)

// Stage selects a fixed description. Never retain raw errors, request paths,
// SDP, device identifiers or strings returned by camera firmware.
type Stage uint8

const (
	HTTPInput Stage = iota + 1
	HTTPProbe
	HTTPRemux
	HTTPTranscode
	WebRTCNative
	WebRTCRelay
	TalkOpen
	BroadcastOpen
	ScheduledOpen
	XiaomiReconnect
	ReplayOffer
	ReplaySeekOffer
	SpeakerRead
	SpeakerWrite
)

var stageNames = [...]struct{ area, label string }{
	ReplayOffer:     {"webrtc", "兼容回放 · 协商 SDP"},
	ReplaySeekOffer: {"webrtc", "告警定位回放 · 协商 SDP"},
	SpeakerRead:     {"broadcast", "设备喇叭 · 读取输出能力与范围"},
	SpeakerWrite:    {"broadcast", "设备喇叭 · 设置并回读音量"},
	HTTPInput:       {"media", "HTTP 预览 · 获取媒体源"},
	HTTPProbe:       {"media", "HTTP 预览 · 探测视频编码"},
	HTTPRemux:       {"media", "HTTP 预览 · 原码流封装初始化"},
	HTTPTranscode:   {"media", "HTTP 预览 · 兼容转码初始化"},
	WebRTCNative:    {"webrtc", "原生 WebRTC · 协商 SDP"},
	WebRTCRelay:     {"webrtc", "go2rtc · 协商 SDP"},
	TalkOpen:        {"talk", "人工对讲 · 建立回传通道"},
	BroadcastOpen:   {"broadcast", "人工广播 · 建立回传通道"},
	ScheduledOpen:   {"broadcast", "定时广播 · 建立回传通道"},
	XiaomiReconnect: {"xiaomi", "小米音频 · 重连并补发当前帧"},
}

func RecordStage(stage Stage, start time.Time, err error) {
	if stage == 0 || int(stage) >= len(stageNames) || start.IsZero() {
		return
	}
	s := stageNames[stage]
	elapsed := max(time.Since(start).Milliseconds(), 0)
	e := Entry{Area: s.area, Error: s.label, Level: "info", Result: "成功", DurationMS: &elapsed}
	if err != nil {
		e.Level = "error"
		var timeout net.Error
		switch {
		case errors.Is(err, context.Canceled):
			e.Level, e.Result = "info", "已取消"
		case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
			e.Result = "超时"
		case errors.Is(err, media.ErrBudget):
			e.Result = "转码额度已满或未启用"
		case errors.Is(err, media.ErrFormat):
			e.Result = "媒体格式不受支持"
		case errors.Is(err, media.ErrClosed), errors.Is(err, model.ErrDisabled):
			e.Level, e.Result = "warn", "通道已关闭或停用"
		case errors.Is(err, model.ErrInvalidCredentials), errors.Is(err, model.ErrUnauthorized):
			e.Result = "认证失败"
		case errors.Is(err, model.ErrConflict):
			e.Level, e.Result = "warn", "通道占用"
		case errors.Is(err, model.ErrUnsupported):
			e.Result = "能力不支持"
		default:
			e.Result = "失败"
		}
	}
	Runtime.add(e)
}
