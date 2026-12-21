package control

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// 本文件落实 SEC-PRIV-02：平台出站默认拒绝 + 白名单。
// 所有访问 go2rtc / ONVIF 设备 / 外部媒体服务器的 HTTP 客户端都必须使用本文件构造的客户端。
// 小米设备与厂商云之间的通信属设备固有行为，平台侧不主动外传、不代理其云流量。

func defaultAllowNets() []*net.IPNet {
	cidrs := []string{
		"127.0.0.0/8",
		"::1/128",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"169.254.0.0/16", // 仅用于本地链路设备发现，不含任何公网地址
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, network, err := net.ParseCIDR(cidr)
		if err == nil {
			out = append(out, network)
		}
	}
	return out
}

func parseAllowEntries(entries []string) ([]*net.IPNet, error) {
	out := make([]*net.IPNet, 0, len(entries))
	for _, entry := range entries {
		value := strings.TrimSpace(entry)
		if value == "" || strings.HasPrefix(value, "<") {
			// 忽略未替换的占位符，避免把占位符误当成合法地址。
			continue
		}
		if strings.Contains(value, "/") {
			_, network, err := net.ParseCIDR(value)
			if err != nil {
				return nil, fmt.Errorf("出站白名单 CIDR 非法: %s", value)
			}
			out = append(out, network)
			continue
		}
		ip := net.ParseIP(value)
		if ip == nil {
			return nil, fmt.Errorf("出站白名单 IP 非法: %s", value)
		}
		bits := 128
		if ip.To4() != nil {
			bits = 32
		}
		out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return out, nil
}

// NewEgressDialer 返回仅允许连接白名单网段的 DialContext。
// 域名先解析，再逐个校验解析结果；只要有一个解析结果不在白名单就整体拒绝，防止 DNS 绕过。
func NewEgressDialer(extraAllowlist []string) (func(context.Context, string, string) (net.Conn, error), error) {
	networks := defaultAllowNets()
	extra, err := parseAllowEntries(extraAllowlist)
	if err != nil {
		return nil, err
	}
	networks = append(networks, extra...)

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("出站地址格式非法: %w", err)
		}
		addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("出站域名解析失败（默认拒绝）: %w", err)
		}
		if len(addresses) == 0 {
			return nil, fmt.Errorf("出站域名无解析结果（默认拒绝）: %s", host)
		}
		for _, address := range addresses {
			if !ipAllowed(address.IP, networks) {
				return nil, fmt.Errorf("出站被安全策略拒绝: %s", host)
			}
		}
		// 只连接本次校验过的 IP，避免在实际连接时再次解析。保留 IPv6 区域标识。
		var dialer net.Dialer
		for _, address := range addresses {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(address.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			err = dialErr
		}
		return nil, err
	}, nil
}

func ipAllowed(ip net.IP, networks []*net.IPNet) bool {
	for _, network := range networks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// NewEgressHTTPClient 构造受出站白名单约束的 HTTP 客户端。
// 超时固定，避免对端不可达时挂死。
func NewEgressHTTPClient(extraAllowlist []string) (*http.Client, error) {
	dialer, err := NewEgressDialer(extraAllowlist)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DialContext:         dialer,
		MaxIdleConns:        16,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second}, nil
}
