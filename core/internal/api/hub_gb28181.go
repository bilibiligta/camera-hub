package api

import "camera-hub/internal/protocol"

// Go2RTC 返回 Hub 持有的 go2rtc 客户端，供国标平台端注册视频源。
// 该客户端只走配置里的出站白名单，避免国标服务绕过网络策略。
func (h *Hub) Go2RTC() *protocol.Go2RTCClient {
	if h == nil {
		return nil
	}
	return h.go2rtc
}
