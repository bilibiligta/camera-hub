// Package gb28181 封装国标平台侧（SIP UAS）能力。
//
// 安全约束（重要）：
//  1. 本包只做视频接入与点流，不提供任何执行器入口；不得通过本包下发云台、对讲、门锁指令。
//  2. 设备告警只转发为提醒事件（model.EventGB28181Alarm），绝不触发自动化动作。
//  3. SIP 摘要认证密钥只从配置/环境变量进入内存，不写日志、不放 URL、不落盘。
//  4. 默认禁用；启用时缺少密钥或非法监听地址必须拒绝启动（fail-closed）。
package gb28181

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"camera-hub/internal/model"
	gbsip "github.com/mickeyzzc/gb28181-go/platform/sip"
)

// sipConfig 把平台配置映射为库侧配置。字段含义见 model.GB28181Config。
func sipConfig(cfg model.GB28181Config) gbsip.Config {
	on := true
	return gbsip.Config{
		Enabled:           true,
		SIPListen:         cfg.SIPListen,
		ServerID:          cfg.ServerID,
		Realm:             cfg.Realm,
		Password:          cfg.Password,
		MediaTransport:    cfg.MediaTransport,
		PortRange:         cfg.PortRange,
		HeartbeatInterval: cfg.HeartbeatInterval,
		CatalogInterval:   cfg.CatalogInterval,
		AllowedDeviceIDs:  append([]string(nil), cfg.AllowedDeviceIDs...),
		StrictAuth:        cfg.StrictAuth,
		SIPTransport:      "udp",
		SubscribeCatalog:  &on,
		SubscribeAlarm:    &on,
	}
}

// validateConfig 在启动前做 fail-closed 校验。
// 只校验会改变监听面/认证面的字段，避免历史配置中的无关字段阻塞主程序。
func validateConfig(cfg model.GB28181Config) error {
	if strings.TrimSpace(cfg.Password) == "" {
		return fmt.Errorf("GB28181 已启用但未配置认证密钥：请设置环境变量 %sPASSWORD", model.GB28181EnvPrefix)
	}
	if strings.HasPrefix(strings.TrimSpace(cfg.Password), "<") {
		return fmt.Errorf("GB28181 认证密钥仍为示例占位符")
	}
	if len(cfg.ServerID) != 20 {
		return fmt.Errorf("GB28181 server_id 必须是 20 位国标编号")
	}
	for _, r := range cfg.ServerID {
		if r < '0' || r > '9' {
			return fmt.Errorf("GB28181 server_id 必须全部为数字")
		}
	}
	if strings.TrimSpace(cfg.Realm) == "" {
		return fmt.Errorf("GB28181 realm 不能为空")
	}
	switch cfg.MediaTransport {
	case "udp", "tcp-passive", "tcp-active":
	default:
		return fmt.Errorf("GB28181 media_transport 仅支持 udp/tcp-passive/tcp-active")
	}
	lo, hi, err := parsePortRange(cfg.PortRange)
	if err != nil {
		return err
	}
	if hi < lo {
		return fmt.Errorf("GB28181 port_range 上限不能小于下限")
	}
	// 本地 H264 源不鉴权，必须限制在环回地址，避免局域网任意访问视频流。
	host, _, err := net.SplitHostPort(cfg.StreamSourceListen)
	if err != nil {
		return fmt.Errorf("GB28181 stream_source_listen 必须为 host:port: %w", err)
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("GB28181 stream_source_listen 仅允许环回地址（127.0.0.1 或 ::1）")
	}
	return nil
}

// parsePortRange 解析 "lo-hi" 形式的 RTP 端口池。
func parsePortRange(value string) (int, int, error) {
	parts := strings.SplitN(strings.TrimSpace(value), "-", 2)
	if len(parts) == 0 || parts[0] == "" {
		return 0, 0, fmt.Errorf("GB28181 port_range 格式应为 lo-hi")
	}
	lo, err := strconv.Atoi(parts[0])
	if err != nil || lo < 1 || lo > 65535 {
		return 0, 0, fmt.Errorf("GB28181 port_range 下限非法")
	}
	hi := lo
	if len(parts) == 2 {
		hi, err = strconv.Atoi(parts[1])
		if err != nil || hi < 1 || hi > 65535 {
			return 0, 0, fmt.Errorf("GB28181 port_range 上限非法")
		}
	}
	return lo, hi, nil
}

// isLoopbackHost 判断源流监听地址是否只在环回口。
func isLoopbackHost(host string) bool {
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
