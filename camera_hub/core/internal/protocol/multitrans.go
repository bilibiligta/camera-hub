package protocol

import (
	"net"
	"net/url"
	"strconv"

	"camera-hub/internal/model"
)

// MULTITRANS 只向设备端口发起连接。域名由注入的出站拨号器一次解析并校验，
// 不在这里另行查询 DNS。允许匿名回环端点，禁止向其发送设备认证。
func multitransTarget(raw string) (string, *url.Userinfo, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "rtsp" || u.Hostname() == "" {
		return "", nil, model.ErrUnsupported
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && !allowedMultitransPeer(ip, u.User) {
		return "", nil, model.ErrUnsupported
	}
	if u.User != nil {
		if pass, ok := u.User.Password(); !ok || pass == "" || u.User.Username() == "" {
			return "", nil, model.ErrInvalidCredentials
		}
	}
	port := u.Port()
	if port == "" {
		port = "554"
	}
	if v, err := strconv.ParseUint(port, 10, 16); err != nil || v == 0 {
		return "", nil, model.ErrUnsupported
	}
	return net.JoinHostPort(u.Hostname(), port), u.User, nil
}

func allowedMultitransPeer(ip net.IP, user *url.Userinfo) bool {
	return ip.IsPrivate() || (ip.IsLoopback() && user == nil)
}
