package protocol

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"camera-hub/internal/model"
)

// ONVIFAdapter 是一个轻量的 ONVIF SOAP 客户端（仅标准库实现）。
// 覆盖：WS-Discovery 发现、GetStreamUri、PTZ ContinuousMove/Stop、
// SetAudioEncoderConfiguration 尽力控制、Events PullMessages 订阅。
// 如需更完整的 ONVIF Profile T/S/G 能力，可在保持 Adapter 接口不变的前提下替换实现。
type ONVIFAdapter struct {
	device   *model.Device
	endpoint string
	username string
	password string
	profile  string
	http     *http.Client
	go2rtc   *Go2RTCClient
}

// NewONVIFAdapter 构造 ONVIF 适配器。凭据来自配置（仅环境变量注入），不硬编码。
func NewONVIFAdapter(cfg model.DeviceConfig, client *http.Client, go2rtc *Go2RTCClient) *ONVIFAdapter {
	profile := cfg.ONVIFProfile
	if strings.TrimSpace(profile) == "" {
		profile = "Profile_1"
	}
	return &ONVIFAdapter{
		device:   newDevice(cfg),
		endpoint: cfg.ONVIFEndpoint,
		username: cfg.Username,
		password: cfg.Password,
		profile:  profile,
		http:     client,
		go2rtc:   go2rtc,
	}
}

// Device 返回统一设备模型。
func (a *ONVIFAdapter) Device() *model.Device { return a.device }

// soap 发送一条 SOAP 请求并返回响应体文本。凭据只出现在 WS-Security 头，不写日志。
func (a *ONVIFAdapter) soap(ctx context.Context, body string) (string, error) {
	if strings.TrimSpace(a.endpoint) == "" {
		return "", fmt.Errorf("ONVIF 设备地址未配置")
	}
	envelope := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" ` +
		`xmlns:tds="http://www.onvif.org/ver10/device/wsdl" ` +
		`xmlns:trt="http://www.onvif.org/ver10/media/wsdl" ` +
		`xmlns:tptz="http://www.onvif.org/ver20/ptz/wsdl" ` +
		`xmlns:tev="http://www.onvif.org/ver10/events/wsdl" ` +
		`xmlns:tt="http://www.onvif.org/ver10/schema">` +
		`<s:Header>` + a.securityHeader() + `</s:Header>` +
		`<s:Body>` + body + `</s:Body></s:Envelope>`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, strings.NewReader(envelope))
	if err != nil {
		return "", fmt.Errorf("构造 ONVIF 请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/soap+xml; charset=utf-8")
	resp, err := a.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("ONVIF 请求失败: %w", err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("读取 ONVIF 响应失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("ONVIF 返回状态码 %d", resp.StatusCode)
	}
	return string(payload), nil
}

// securityHeader 生成 WS-Security UsernameToken（PasswordDigest）。
func (a *ONVIFAdapter) securityHeader() string {
	if strings.TrimSpace(a.username) == "" {
		return ""
	}
	created := time.Now().UTC().Format(time.RFC3339)
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		return ""
	}
	nonce := base64.StdEncoding.EncodeToString(nonceBytes)
	digestInput := string(nonceBytes) + created + a.password
	sum := sha1.Sum([]byte(digestInput))
	digest := base64.StdEncoding.EncodeToString(sum[:])
	return fmt.Sprintf(
		`<s:Security s:mustUnderstand="true" xmlns:wsse="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd" xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">`+
			`<wsse:UsernameToken><wsse:Username>%s</wsse:Username>`+
			`<wsse:Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">%s</wsse:Password>`+
			`<wsse:Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">%s</wsse:Nonce>`+
			`<wsu:Created>%s</wsu:Created></wsse:UsernameToken></s:Security>`,
		xmlEscape(a.username), xmlEscape(digest), xmlEscape(nonce), xmlEscape(created))
}

func xmlEscape(value string) string {
	var buffer bytes.Buffer
	_ = xml.EscapeText(&buffer, []byte(value))
	return buffer.String()
}

// SourceURL 通过 GetStreamUri 取得设备原始 RTSP 地址，供本地录像使用。
func (a *ONVIFAdapter) SourceURL(ctx context.Context) (string, error) {
	body := fmt.Sprintf(
		`<trt:GetStreamUri><trt:StreamSetup><tt:Stream>RTP-multicast</tt:Stream>`+
			`<tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport></trt:StreamSetup>`+
			`<trt:ProfileToken>%s</trt:ProfileToken></trt:GetStreamUri>`,
		xmlEscape(a.profile))
	response, err := a.soap(ctx, body)
	if err != nil {
		return "", err
	}
	uri, err := extractFirst(response, `(?s)<(?:trt:|tt:)?Uri>(.*?)</(?:trt:|tt:)?Uri>`)
	if err != nil {
		return "", fmt.Errorf("解析 GetStreamUri 响应失败: %w", err)
	}
	return strings.TrimSpace(uri), nil
}

// StreamURL 通过 GetStreamUri 取得设备 RTSP 地址，再注册进 go2rtc。
func (a *ONVIFAdapter) StreamURL(ctx context.Context) (string, error) {
	uri, err := a.SourceURL(ctx)
	if err != nil {
		return "", err
	}
	if err := a.go2rtc.EnsureStream(ctx, a.device.ID, uri); err != nil {
		return "", err
	}
	a.device.StreamURL = a.go2rtc.StreamURL(a.device.ID)
	return a.device.StreamURL, nil
}

// PTZ 执行 ContinuousMove 或 Stop。
// 连续转动的时长/冷却由 control 层强制截断，本适配器不接收无限指令。
func (a *ONVIFAdapter) PTZ(ctx context.Context, cmd model.PTZCommand) error {
	profile := xmlEscape(a.profile)
	if cmd.Direction == model.PTZStop {
		body := fmt.Sprintf(
			`<tptz:Stop><tptz:ProfileToken>%s</tptz:ProfileToken>`+
				`<tptz:PanTilt>true</tptz:PanTilt><tptz:Zoom>true</tptz:Zoom></tptz:Stop>`,
			profile)
		_, err := a.soap(ctx, body)
		return err
	}
	speed := cmd.Speed
	if speed <= 0 {
		speed = 0.5
	}
	if speed > 1 {
		speed = 1
	}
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
	default:
		return model.ErrUnsupported
	}
	body := fmt.Sprintf(
		`<tptz:ContinuousMove><tptz:ProfileToken>%s</tptz:ProfileToken><tptz:Velocity>`+
			`<tt:PanTilt x="%s" y="%s"/><tt:Zoom x="%s"/>`+
			`</tptz:Velocity></tptz:ContinuousMove>`,
		profile,
		strconv.FormatFloat(x, 'f', -1, 64),
		strconv.FormatFloat(y, 'f', -1, 64),
		strconv.FormatFloat(z, 'f', -1, 64))
	_, err := a.soap(ctx, body)
	return err
}

// Audio 尽力通过 AudioEncoderConfiguration 控制设备声音编码。
// ONVIF 标准没有统一的"声音开关"；不同厂商对 Bitrate=0 的解释不同，实际以设备为准。
// 需要可靠的静音时，应优先使用设备厂商的本地方式。
func (a *ONVIFAdapter) Audio(ctx context.Context, on bool) error {
	listBody := `<trt:GetAudioEncoderConfigurations/>`
	response, err := a.soap(ctx, listBody)
	if err != nil {
		return err
	}
	token, err := extractFirst(response, `<trt:Configuration[^>]*token="([^"]+)"`)
	if err != nil {
		return model.ErrUnsupported
	}
	bitrate := 0
	if on {
		bitrate = 64
	}
	body := fmt.Sprintf(
		`<trt:SetAudioEncoderConfiguration><trt:Configuration token="%s">`+
			`<tt:Name>camera-hub-audio</tt:Name><tt:UseCount>0</tt:UseCount>`+
			`<tt:Encoding>G711</tt:Encoding><tt:Bitrate>%d</tt:Bitrate>`+
			`<tt:SampleRate>8</tt:SampleRate><tt:SessionTimeout>PT10S</tt:SessionTimeout>`+
			`</trt:Configuration><trt:ForcePersistence>true</trt:ForcePersistence>`+
			`</trt:SetAudioEncoderConfiguration>`,
		xmlEscape(token), bitrate)
	_, err = a.soap(ctx, body)
	return err
}

// Talk 不支持：ONVIF 没有标准双向对讲接口。
// 对讲能力请通过 go2rtc WebRTC backchannel（若当前版本支持）或小米 cs2 会话实现。
func (a *ONVIFAdapter) Talk(ctx context.Context, on bool) error {
	return model.ErrUnsupported
}

// Events 通过 PullMessages 轮询 ONVIF 事件，并将 topic 映射为统一事件类型。
// topic 映射依据 ONVIF Analytics / RuleEngine 规范中的常见主题。
func (a *ONVIFAdapter) Events(ctx context.Context) (<-chan model.Event, error) {
	channel := make(chan model.Event, 16)
	go func() {
		defer close(channel)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.pullMessages(ctx, channel)
			}
		}
	}()
	return channel, nil
}

func (a *ONVIFAdapter) pullMessages(ctx context.Context, out chan<- model.Event) {
	body := `<tev:PullMessages><tev:Timeout>PT5S</tev:Timeout><tev:MessageLimit>50</tev:MessageLimit></tev:PullMessages>`
	response, err := a.soap(ctx, body)
	if err != nil {
		return
	}
	re := regexp.MustCompile(`(?s)<(?:tt:|tev:)?Topic[^>]*>(.*?)</(?:tt:|tev:)?Topic>`)
	for _, match := range re.FindAllStringSubmatch(response, -1) {
		topic := strings.TrimSpace(match[1])
		eventType := mapONVIFTopic(topic)
		if eventType == "" {
			continue
		}
		event := model.Event{
			DeviceID:  a.device.ID,
			Type:      eventType,
			Timestamp: time.Now(),
			Data: map[string]interface{}{
				"topic": topic, // 仅主题字符串，不含任何原始媒体数据
			},
		}
		select {
		case out <- event:
		default:
			// 事件通道积压时丢弃，避免阻塞设备取数。
		}
	}
}

// mapONVIFTopic 把 ONVIF 事件主题映射为统一事件类型。
func mapONVIFTopic(topic string) model.EventType {
	value := strings.ToLower(topic)
	switch {
	case strings.Contains(value, "human"):
		return model.EventHuman
	case strings.Contains(value, "motionalarm"), strings.Contains(value, "motion"):
		return model.EventMotion
	case strings.Contains(value, "detectedsound"), strings.Contains(value, "audiosource"):
		return model.EventSound
	case strings.Contains(value, "fielddetector"), strings.Contains(value, "area"):
		return model.EventAreaIntrusion
	case strings.Contains(value, "linedetector"), strings.Contains(value, "line"):
		return model.EventLineCross
	case strings.Contains(value, "loiter"):
		return model.EventLoiter
	default:
		return ""
	}
}

func extractFirst(text, pattern string) (string, error) {
	re := regexp.MustCompile(pattern)
	match := re.FindStringSubmatch(text)
	if len(match) < 2 {
		return "", fmt.Errorf("未找到匹配字段")
	}
	return strings.TrimSpace(match[1]), nil
}

// Discover 通过 WS-Discovery（UDP 组播）发现局域网内 ONVIF 设备，返回设备服务地址。
// 仅使用本地组播，不访问任何云端服务。
func Discover(ctx context.Context, timeout time.Duration) ([]string, error) {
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
	_ = connection.SetDeadline(time.Now().Add(timeout))
	probe := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" ` +
		`xmlns:tds="http://www.onvif.org/ver10/device/wsdl">` +
		`<s:Body><tds:Probe><tds:Types>tds:Device</tds:Types></tds:Probe></s:Body></s:Envelope>`
	target := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 3702}
	if _, err := connection.WriteToUDP([]byte(probe), target); err != nil {
		return nil, fmt.Errorf("发送 ONVIF 探测失败: %w", err)
	}
	re := regexp.MustCompile(`(?s)<[A-Za-z0-9]*:?XAddrs>(.*?)</[A-Za-z0-9]*:?XAddrs>`)
	seen := make(map[string]bool)
	buffer := make([]byte, 65535)
	for {
		count, _, err := connection.ReadFromUDP(buffer)
		if err != nil {
			break
		}
		for _, match := range re.FindAllStringSubmatch(string(buffer[:count]), -1) {
			for _, address := range strings.Fields(strings.TrimSpace(match[1])) {
				if strings.HasPrefix(address, "http") {
					seen[address] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for address := range seen {
		out = append(out, address)
	}
	return out, nil
}
