package protocol

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
)

// ONVIFAdapter 从设备服务定位 Media、PTZ 和 Events，各服务可能使用不同的路径或端口。
type ONVIFAdapter struct {
	subscriptionStatus
	device   *model.Device
	override string
	endpoint *url.URL
	username string
	password string
	http     *http.Client
	go2rtc   *Go2RTCClient
	talk     *RelayTalk

	serviceMu sync.Mutex
	services  *onvifServices
	profileMu sync.Mutex
	profile   string
	selection onvifSelection

	previewMu     sync.Mutex
	preview       string
	lowRegistered bool
	limiter       *TranscodeLimiter
	closed        bool
}

type onvifServices struct {
	media, ptz, events string
}

func NewONVIFAdapter(cfg model.DeviceConfig, client *http.Client, go2rtc *Go2RTCClient) *ONVIFAdapter {
	endpoint := strings.TrimSpace(cfg.ONVIFEndpoint)
	if endpoint != "" && !strings.Contains(endpoint, "://") {
		endpoint = "http://" + endpoint
		if !strings.Contains(strings.TrimPrefix(endpoint, "http://"), "/") {
			endpoint += "/onvif/device_service"
		}
	}
	address, err := url.Parse(endpoint)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") ||
		address.Hostname() == "" || address.User != nil || address.Fragment != "" {
		address = nil
	} else if address.Path == "" || address.Path == "/" {
		address.Path = "/onvif/device_service"
	}
	// 保留出站白名单和超时，禁止重定向将整个 SOAP 认证报文转发给其他主机。
	if client != nil {
		local := *client
		local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &local
	}
	a := &ONVIFAdapter{
		device: newDevice(cfg), endpoint: address,
		username: cfg.Username, password: cfg.Password,
		profile: strings.TrimSpace(cfg.ONVIFProfile),
		http:    client, go2rtc: go2rtc, talk: NewRelayTalk(go2rtc, cfg.ID),
	}
	if cfg.ONVIFVideo == "rtsp" {
		a.override = RTSPWithCredentials(cfg.RTSPURL, "", "")
	}
	a.talk.separateSource = a.SourceURL
	if cfg.TalkProtocol == model.TalkProtocolMultitrans {
		a.talk.multitransSource = a.SourceURL
	}
	return a
}

func (a *ONVIFAdapter) Device() *model.Device { return a.device }

// 摄像头可能返回通配地址或相对路径。仅接受同一台设备的服务和媒体流。
func (a *ONVIFAdapter) deviceURL(raw string, stream bool) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || raw == "" || a.endpoint == nil || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("ONVIF 设备返回的地址无效")
	}
	if stream {
		if u.Scheme != "rtsp" && u.Scheme != "rtsps" {
			return nil, errors.New("ONVIF 设备未返回 RTSP 地址")
		}
	} else {
		u = a.endpoint.ResolveReference(u)
		if u.User != nil || (u.Scheme != "http" && u.Scheme != "https") ||
			(a.endpoint.Scheme == "https" && u.Scheme != "https") {
			return nil, errors.New("ONVIF 服务地址无效")
		}
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsUnspecified() {
		host := a.endpoint.Hostname()
		if u.Port() != "" {
			host = net.JoinHostPort(host, u.Port())
		} else if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		u.Host = host
	}
	if !strings.EqualFold(u.Hostname(), a.endpoint.Hostname()) {
		return nil, errors.New("ONVIF 服务或媒体地址与设备主机不匹配")
	}
	return u, nil
}

// 只缓存成功的发现结果。老固件可能仅支持统一的设备服务地址。
func (a *ONVIFAdapter) resolveServices(ctx context.Context) (*onvifServices, error) {
	a.serviceMu.Lock()
	defer a.serviceMu.Unlock()
	if a.services != nil {
		return a.services, nil
	}
	if a.endpoint == nil || a.http == nil {
		return nil, errors.New("请检查 ONVIF 设备地址和 HTTP 客户端")
	}
	endpoint := a.endpoint.String()
	response, err := a.soap(ctx, endpoint, deviceNS+"/GetCapabilities",
		`<tds:GetCapabilities><tds:Category>All</tds:Category></tds:GetCapabilities>`)
	if errors.Is(err, model.ErrUnsupported) {
		response, err = a.soap(ctx, endpoint, deviceNS+"/GetServices",
			`<tds:GetServices><tds:IncludeCapability>false</tds:IncludeCapability></tds:GetServices>`)
	}
	if err != nil && !errors.Is(err, model.ErrUnsupported) {
		return nil, err
	}
	services := &onvifServices{media: endpoint, ptz: endpoint, events: endpoint}
	if err == nil {
		media, ptz, events := response.Media, response.PTZ, response.Events
		for _, service := range response.Services {
			switch strings.TrimSpace(service.Namespace) {
			case mediaNS:
				media = service.XAddr
			case ptzNS:
				ptz = service.XAddr
			case eventsNS:
				events = service.XAddr
			}
		}
		for field, raw := range map[*string]string{&services.media: media, &services.ptz: ptz, &services.events: events} {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			// 单项地址失效时仍可尝试统一端点，不影响其他服务。
			if u, err := a.deviceURL(raw, false); err == nil {
				*field = u.String()
			}
		}
	}
	a.services = services
	return services, nil
}

func (a *ONVIFAdapter) profileToken(ctx context.Context, media string) (string, error) {
	selection, err := a.profiles(ctx, media, false)
	return selection.main, err
}

// SourceURL 仅供本机媒体管道使用，带凭据的地址不得写入设备模型或日志。
func (a *ONVIFAdapter) SourceURL(ctx context.Context) (string, error) {
	if a.override != "" {
		return a.override, nil
	}
	services, err := a.resolveServices(ctx)
	if err != nil {
		return "", err
	}
	profile, err := a.profileToken(ctx, services.media)
	if err != nil {
		return "", err
	}
	return a.sourceForProfile(ctx, services.media, profile)
}

func (a *ONVIFAdapter) sourceForProfile(ctx context.Context, media, profile string) (string, error) {
	body := fmt.Sprintf(
		`<trt:GetStreamUri><trt:StreamSetup><tt:Stream>RTP-Unicast</tt:Stream>`+
			`<tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport></trt:StreamSetup>`+
			`<trt:ProfileToken>%s</trt:ProfileToken></trt:GetStreamUri>`, xmlEscape(profile))
	response, err := a.soap(ctx, media, mediaNS+"/GetStreamUri", body)
	if err != nil {
		return "", err
	}
	uri, err := a.deviceURL(response.URI, true)
	if err != nil {
		return "", err
	}
	if a.username != "" && uri.User == nil {
		uri.User = url.UserPassword(a.username, a.password)
	}
	return uri.String(), nil
}

// RawStreamURL 按原设备名注册录像和本地算法的输入，不占用预览转码额度。
func (a *ONVIFAdapter) RawStreamURL(ctx context.Context) (string, error) {
	uri, err := a.SourceURL(ctx)
	if err != nil {
		return "", err
	}
	if err := a.go2rtc.EnsureStream(ctx, a.device.ID, uri); err != nil {
		return "", err
	}
	return a.go2rtc.StreamURL(a.device.ID), nil
}

// PTZ 除控制器的定时 Stop 外还向设备发送超时，防止网络断开后持续转动。
func (a *ONVIFAdapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	if !cmd.Direction.Valid() {
		return model.ErrUnsupported
	}
	services, err := a.resolveServices(ctx)
	if err != nil {
		return err
	}
	selection, err := a.profiles(ctx, services.media, false)
	if err != nil {
		return err
	}
	profile := xmlEscape(selection.ptz)
	if cmd.Direction == model.PTZStop {
		// ONVIF 规定省略两个可选参数时停止所有轴，兼容无光学变焦的球机。
		body := `<tptz:Stop><tptz:ProfileToken>` + profile + `</tptz:ProfileToken></tptz:Stop>`
		_, err := a.soap(ctx, services.ptz, ptzNS+"/Stop", body)
		return err
	}
	speed := cmd.Speed
	if speed <= 0 || math.IsNaN(speed) {
		speed = 0.5
	}
	speed = min(speed, 1)
	var x, y, z float64
	switch cmd.Direction {
	case model.PTZUp:
		y = speed
	case model.PTZDown:
		y = -speed
	case model.PTZLeft:
		x = -speed
	case model.PTZRight:
		x = speed
	case model.PTZIn:
		z = speed
	case model.PTZOut:
		z = -speed
	}
	velocity := fmt.Sprintf(`<tt:PanTilt x="%g" y="%g"/>`, x, y)
	if z != 0 {
		velocity = fmt.Sprintf(`<tt:Zoom x="%g"/>`, z)
	}
	duration := cmd.DurationMS
	if duration <= 0 || duration > 2000 {
		duration = 2000
	}
	seconds := strconv.FormatFloat(float64(duration)/1000, 'f', -1, 64)
	body := fmt.Sprintf(`<tptz:ContinuousMove><tptz:ProfileToken>%s</tptz:ProfileToken>`+
		`<tptz:Velocity>%s</tptz:Velocity><tptz:Timeout>PT%sS</tptz:Timeout></tptz:ContinuousMove>`,
		profile, velocity, seconds)
	_, err = a.soap(ctx, services.ptz, ptzNS+"/ContinuousMove", body)
	return err
}

// Audio 预览静音由播放器控制，禁止为此改写摄像头音频编码配置。
func (a *ONVIFAdapter) Audio(context.Context, bool) error { return model.ErrUnsupported }

// Talk 使用已注册 RTSP 源的回传通道。仅支持由 go2rtc 成功协商的机型。
func (a *ONVIFAdapter) Talk(ctx context.Context, on bool) error {
	err := a.talk.Talk(ctx, on)
	if on && err != nil {
		diagnostics.Record("onvif", "error", "标准音频回传失败: "+err.Error())
	}
	if on && errors.Is(err, model.ErrUnsupported) && a.talk.multitransSource == nil {
		if ctx.Value(model.TalkModeKey{}) == model.TalkAuto && ctx.Err() == nil {
			err = a.talk.Talk(context.WithValue(ctx, model.TalkModeKey{}, model.TalkSeparate), true)
			if !errors.Is(err, model.ErrUnsupported) {
				diagnostics.Record("onvif", "info", "独立 RTSP 音频回传已建立")
				return err
			}
			diagnostics.Record("onvif", "error", "独立 RTSP 音频回传失败: "+err.Error())
			return errors.New("标准和独立 RTSP 回传均未协商成功，请检查设备音频输出和回传协议")
		}
		return errors.New("ONVIF 音频回传协商失败，请尝试独立 RTSP 连接，或在设备设置中选择适配的对讲方式")
	}
	return err
}

func (a *ONVIFAdapter) WriteTalkAudio(ctx context.Context, alaw []byte) error {
	return a.talk.WriteTalkAudio(ctx, alaw)
}

func (a *ONVIFAdapter) Close() error {
	_ = a.talk.Talk(context.Background(), false)
	a.previewMu.Lock()
	defer a.previewMu.Unlock()
	if a.closed {
		return nil
	}
	a.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var err error
	if a.limiter.DropPreview(a.device.ID) {
		err = a.go2rtc.DeleteStream(ctx, ".camera-hub-h264-"+a.device.ID)
	}
	if a.lowRegistered {
		err = errors.Join(err, a.go2rtc.DeleteStream(ctx, onvifLowStreamName(a.device.ID)))
	}
	return err
}

// Discover 通过 WS-Discovery（UDP 组播）发现局域网内 ONVIF 设备，返回设备服务地址。
// 仅使用本地组播，不访问任何云端服务。
func Discover(ctx context.Context, timeout time.Duration) ([]string, error) {
	return DiscoverAt(ctx, "", timeout)
}

// DiscoverAt 支持指定设备地址的单播探测，适用于 Tailscale、ZeroTier 或禁止组播的网络。
// target 可填写 IP、主机名或带端口的地址，留空时使用标准 ONVIF 组播。
func DiscoverAt(ctx context.Context, target string, timeout time.Duration) ([]string, error) {
	connection, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, fmt.Errorf("启动 ONVIF 发现失败: %w", err)
	}
	defer connection.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = connection.Close()
		case <-done:
		}
	}()
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	deadline := time.Now().Add(timeout)
	_ = connection.SetDeadline(deadline)
	lookupCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	messageID, err := discoveryMessageID()
	if err != nil {
		return nil, fmt.Errorf("生成 ONVIF 发现消息编号失败")
	}
	probe := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope" ` +
		`xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" ` +
		`xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery" ` +
		`xmlns:dn="http://www.onvif.org/ver10/network/wsdl">` +
		`<e:Header><a:MessageID>` + messageID + `</a:MessageID>` +
		`<a:To>urn:schemas-xmlsoap-org:ws:2005:04:discovery</a:To>` +
		`<a:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe</a:Action></e:Header>` +
		`<e:Body><d:Probe><d:Types>dn:NetworkVideoTransmitter</d:Types></d:Probe></e:Body></e:Envelope>`
	destination := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 3702}
	if strings.TrimSpace(target) != "" {
		destination, err = net.ResolveUDPAddr("udp4", target)
		if err != nil || destination.IP == nil {
			return nil, fmt.Errorf("无效的 ONVIF 单播目标")
		}
		if destination.Port == 0 {
			destination.Port = 3702
		}
	}
	if _, err := connection.WriteToUDP([]byte(probe), destination); err != nil {
		return nil, fmt.Errorf("发送 ONVIF 探测失败: %w", err)
	}
	seen := make(map[string]bool)
	resolved := make(map[string][]net.IP)
	buffer := make([]byte, 65535)
	for len(seen) < 128 {
		count, peer, err := connection.ReadFromUDP(buffer)
		if err != nil {
			break
		}
		for _, address := range parseXAddrs(buffer[:count]) {
			if len(seen) >= 128 {
				break
			}
			if seen[address] || len(address) >= 512 {
				continue
			}
			u, err := url.Parse(address)
			if err == nil && u.RawQuery == "" && u.Fragment == "" && discoveryHostMatches(lookupCtx, u.Hostname(), peer.IP, resolved) {
				seen[address] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for address := range seen {
		out = append(out, address)
	}
	return out, nil
}

// 部分设备仅通告主机名。只在本次探测期间缓存解析结果，每次都与实际 UDP 对端核对。
func discoveryHostMatches(ctx context.Context, host string, peer net.IP, resolved map[string][]net.IP) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.Equal(peer)
	}
	host = strings.ToLower(host)
	ips, ok := resolved[host]
	if !ok {
		if len(resolved) >= 128 || ctx.Err() != nil {
			return false
		}
		// 限制单个失败查询的等待时间，给其他设备保留探测时间。
		lookup, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		defer cancel()
		ips, _ = net.DefaultResolver.LookupIP(lookup, "ip4", host)
		resolved[host] = ips
	}
	for _, ip := range ips {
		if ip.Equal(peer) {
			return true
		}
	}
	return false
}

// discoveryMessageID 为每次 WS-Discovery 探测生成唯一的 MessageID。
func discoveryMessageID() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", value[:4], value[4:6], value[6:8], value[8:10], value[10:]), nil
}

// parseXAddrs 从 WS-Discovery ProbeMatches 中提取受限的 HTTP(S) 服务地址。
func parseXAddrs(payload []byte) []string {
	decoder := xml.NewDecoder(bytes.NewReader(payload))
	seen := make(map[string]bool)
	var out []string
	for {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		start, ok := token.(xml.StartElement)
		if !ok || !strings.EqualFold(start.Name.Local, "XAddrs") {
			continue
		}
		var value string
		if err := decoder.DecodeElement(&value, &start); err != nil {
			continue
		}
		for _, address := range strings.Fields(value) {
			parsed, err := url.Parse(address)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
				continue
			}
			canonical := parsed.String()
			if !seen[canonical] {
				seen[canonical] = true
				out = append(out, canonical)
			}
		}
	}
	return out
}
