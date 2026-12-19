package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/model"
)

// MQTT 主题前缀。MQTT 仅用于本地事件/提醒出站在平台侧不做 MQTT 命令订阅：
// 所有写操作必须走带鉴权的 REST，避免未鉴权的 MQTT 命令成为执行器旁路。
const (
	TopicEvents    = "camera_hub/events/"
	TopicReminders = "camera_hub/reminders/"
	TopicStatus    = "camera_hub/status/"
)

// Publisher 是事件发布接口。
type Publisher interface {
	Publish(topic string, payload interface{}) error
	Close() error
}

// NoopPublisher 在 MQTT 未启用时使用，保证零出站。
type NoopPublisher struct{}

func (NoopPublisher) Publish(topic string, payload interface{}) error { return nil }
func (NoopPublisher) Close() error                                    { return nil }

// MQTTPublisher 是一个仅支持 QoS0 发布的最小 MQTT 3.1.1 客户端（仅标准库）。
// 连接是惰性的：构造时不联网，首次发布才连接，避免启动时产生任何网络动作。
type MQTTPublisher struct {
	broker   string
	clientID string
	username string
	password string

	// dialer 必须来自 control.NewEgressDialer，确保 broker 连接也受出站白名单约束。
	dialer func(context.Context, string, string) (net.Conn, error)

	mu   sync.Mutex
	conn net.Conn
}

// NewPublisher 构造发布器。未启用时返回 NoopPublisher。
func NewPublisher(cfg model.MQTTConfig, dialer func(context.Context, string, string) (net.Conn, error)) (Publisher, error) {
	if !cfg.Enabled {
		return NoopPublisher{}, nil
	}
	if dialer == nil {
		return nil, fmt.Errorf("MQTT 必须使用出站白名单 dialer，拒绝直连")
	}
	host, err := brokerHost(cfg.BrokerURL)
	if err != nil {
		return nil, err
	}
	clientID := strings.TrimSpace(cfg.ClientID)
	if clientID == "" {
		clientID = fmt.Sprintf("camera-hub-%d", time.Now().UnixNano())
	}
	return &MQTTPublisher{
		broker:   host,
		clientID: clientID,
		username: cfg.Username,
		password: cfg.Password,
		dialer:   dialer,
	}, nil
}

func brokerHost(broker string) (string, error) {
	value := strings.TrimSpace(broker)
	if value == "" || strings.HasPrefix(value, "<") {
		return "", fmt.Errorf("MQTT 地址未配置")
	}
	if !strings.Contains(value, "://") {
		value = "tcp://" + value
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("MQTT 地址格式非法: %w", err)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("MQTT 地址缺少主机")
	}
	return parsed.Host, nil
}

func encodeRemainingLength(length int) []byte {
	out := make([]byte, 0, 4)
	for {
		current := length % 128
		length /= 128
		if length > 0 {
			current |= 0x80
		}
		out = append(out, byte(current))
		if length == 0 {
			return out
		}
	}
}

func mqttString(value string) []byte {
	data := []byte(value)
	if len(data) > 65535 {
		data = data[:65535]
	}
	return append([]byte{byte(len(data) >> 8), byte(len(data))}, data...)
}

func (p *MQTTPublisher) connect() error {
	// 出站连接统一走 control.NewEgressDialer：非白名单地址（含公网 broker）会被拒绝。
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDial()
	connection, err := p.dialer(dialCtx, "tcp", p.broker)
	if err != nil {
		return fmt.Errorf("连接 MQTT 代理失败（出站白名单校验）: %w", err)
	}
	// 可变头：协议名 MQTT、级别 4、清理会话标志、keepalive=0（关闭心跳）。
	variable := []byte{0x00, 0x04, 'M', 'Q', 'T', 'T', 0x04, 0x02, 0x00, 0x00}
	payload := mqttString(p.clientID)
	if p.username != "" {
		variable[7] |= 0x80
		payload = append(payload, mqttString(p.username)...)
		if p.password != "" {
			variable[7] |= 0x40
			payload = append(payload, mqttString(p.password)...)
		}
	}
	packet := append([]byte{0x10}, encodeRemainingLength(len(variable)+len(payload))...)
	packet = append(packet, variable...)
	packet = append(packet, payload...)
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := connection.Write(packet); err != nil {
		_ = connection.Close()
		return fmt.Errorf("发送 MQTT CONNECT 失败: %w", err)
	}
	ack := make([]byte, 4)
	if _, err := io.ReadFull(connection, ack); err != nil {
		_ = connection.Close()
		return fmt.Errorf("读取 MQTT CONNACK 失败: %w", err)
	}
	if ack[0] != 0x20 || ack[2] != 0 || ack[3] != 0 {
		_ = connection.Close()
		return fmt.Errorf("MQTT 代理拒绝连接")
	}
	_ = connection.SetDeadline(time.Time{})
	p.conn = connection
	return nil
}

func buildPublishPacket(topic string, payload []byte) []byte {
	body := append(mqttString(topic), payload...)
	packet := append([]byte{0x30}, encodeRemainingLength(len(body))...)
	return append(packet, body...)
}

// Publish 发布一条 QoS0 消息；失败时重连一次。
func (p *MQTTPublisher) Publish(topic string, payload interface{}) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	packet := buildPublishPacket(topic, data)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn == nil {
		if err := p.connect(); err != nil {
			return err
		}
	}
	_ = p.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if _, err := p.conn.Write(packet); err != nil {
		_ = p.conn.Close()
		p.conn = nil
		if err := p.connect(); err != nil {
			return err
		}
		_ = p.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
		if _, err := p.conn.Write(packet); err != nil {
			return fmt.Errorf("发布 MQTT 消息失败: %w", err)
		}
	}
	return nil
}

// Close 关闭连接。
func (p *MQTTPublisher) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil {
		err := p.conn.Close()
		p.conn = nil
		return err
	}
	return nil
}
