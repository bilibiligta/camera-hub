package protocol

import "camera-hub/internal/model"

// MediaRoute 是适配器声明的首选媒体方向。它描述架构选择，不改变当前
// 浏览器 WebRTC 兼容链路。后续原生 RTSP/RTP 后端可以按此字段替换中继。
type MediaRoute string

const (
	MediaRouteAdapter    MediaRoute = "adapter"
	MediaRouteNativeRTSP MediaRoute = "native-rtsp"
	MediaRouteNativeGB   MediaRoute = "native-gb28181"
	MediaRouteGo2RTC     MediaRoute = "go2rtc"
)

// PreferredMediaRoute 返回协议的默认媒体方向。
func PreferredMediaRoute(cfg model.DeviceConfig) MediaRoute {
	if cfg.Protocol == model.ProtocolXiaomi {
		return MediaRouteGo2RTC
	}
	if cfg.Protocol == model.ProtocolGB28181 && cfg.MediaServerURL == "" {
		return MediaRouteNativeGB
	}
	switch cfg.Protocol {
	case model.ProtocolRTSP, model.ProtocolONVIF, model.ProtocolXM, model.ProtocolGB28181:
		return MediaRouteNativeRTSP
	default:
		return MediaRouteAdapter
	}
}

// MediaRouteProvider 由适配器实现，供 API、录像和未来媒体后端选择使用。
type MediaRouteProvider interface {
	PreferredMediaRoute() MediaRoute
}
