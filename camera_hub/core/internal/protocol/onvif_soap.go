package protocol

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"camera-hub/internal/model"
)

const (
	deviceNS        = "http://www.onvif.org/ver10/device/wsdl"
	mediaNS         = "http://www.onvif.org/ver10/media/wsdl"
	ptzNS           = "http://www.onvif.org/ver20/ptz/wsdl"
	eventsNS        = "http://www.onvif.org/ver10/events/wsdl"
	maxSOAPResponse = 1 << 20
)

type onvifProfile struct {
	AudioOutput []struct {
		Token       string `xml:"token,attr"`
		OutputToken string
	} `xml:"Extension>AudioOutputConfiguration"`
	Token  string `xml:"token,attr"`
	Source string `xml:"VideoSourceConfiguration>SourceToken"`
	Video  *struct {
		Width  int `xml:"Resolution>Width"`
		Height int `xml:"Resolution>Height"`
	} `xml:"VideoEncoderConfiguration"`
	PTZ *struct{} `xml:"PTZConfiguration"`
}

// 按元素本地名解析，兼容不同厂商使用的前缀。
type onvifResponse struct {
	OutputConfig  []onvifOutputConfig  `xml:"Configuration"`
	OutputOptions []onvifOutputOptions `xml:"Options"`
	XMLName       xml.Name
	TopicSet      eventTopics
	Summary       *struct {
		From  string `xml:"DataFrom"`
		Until string `xml:"DataUntil"`
		Count int    `xml:"NumberRecordings"`
	} `xml:"Summary"`
	RecordingItems []struct {
		Token string `xml:"RecordingToken"`
	} `xml:"RecordingItem"`
	RecordingInformation *struct {
		From  string `xml:"EarliestRecording"`
		Until string `xml:"LatestRecording"`
	} `xml:"RecordingInformation"`
	Media     string `xml:"Capabilities>Media>XAddr"`
	PTZ       string `xml:"Capabilities>PTZ>XAddr"`
	Events    string `xml:"Capabilities>Events>XAddr"`
	Recording string `xml:"Capabilities>Extension>Recording>XAddr"`
	Search    string `xml:"Capabilities>Extension>Search>XAddr"`
	Replay    string `xml:"Capabilities>Extension>Replay>XAddr"`
	Services  []struct {
		Namespace string
		XAddr     string
	} `xml:"Service"`
	Profiles   []onvifProfile
	URI        string `xml:"MediaUri>Uri"`
	ReplayURI  string `xml:"Uri"`
	Reference  string `xml:"SubscriptionReference>Address"`
	Parameters struct {
		Items []onvifParam `xml:",any"`
	} `xml:"SubscriptionReference>ReferenceParameters"`
	CurrentTime     string
	TerminationTime string
	Notifications   []onvifNotification `xml:"NotificationMessage"`
}

// 只回送订阅标识的文本与名称，禁止拼入设备返回的未校验 XML。
type onvifParam struct {
	XMLName xml.Name
	Value   string `xml:",chardata"`
	IsRef   string `xml:"wsa:IsReferenceParameter,attr"`
}

type onvifFault struct {
	Code       string `xml:"Code>Value"`
	Subcode    string `xml:"Code>Subcode>Value"`
	LegacyCode string `xml:"faultcode"`
}

func (f onvifFault) err() error {
	for _, code := range []string{f.Subcode, f.Code, f.LegacyCode} {
		code = strings.TrimSpace(code)
		switch code[strings.LastIndex(code, ":")+1:] {
		case "NotAuthorized", "FailedAuthentication", "InvalidSecurity":
			return model.ErrInvalidCredentials
		case "ActionNotSupported", "OptionalActionNotImplemented", "PTZNotSupported":
			return model.ErrUnsupported
		}
	}
	return errors.New("ONVIF 设备返回 SOAP 故障")
}

// soap 错误仅返回类别和状态码，避免 URL、设备原文和认证信息进入日志。
func (a *ONVIFAdapter) soap(ctx context.Context, endpoint, action, body string, params ...onvifParam) (*onvifResponse, error) {
	messageID, err := discoveryMessageID()
	if err != nil {
		return nil, errors.New("生成 ONVIF 消息编号失败")
	}
	var refs strings.Builder
	for _, p := range params {
		p.IsRef = "true"
		encoded, err := xml.Marshal(p)
		if err != nil {
			return nil, errors.New("ONVIF 订阅参数无效")
		}
		refs.Write(encoded)
	}
	envelope := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" ` +
		`xmlns:tds="` + deviceNS + `" xmlns:trt="` + mediaNS + `" ` +
		`xmlns:tptz="` + ptzNS + `" xmlns:tev="` + eventsNS + `" ` +
		`xmlns:wsnt="http://docs.oasis-open.org/wsn/b-2" ` +
		`xmlns:wsa="http://www.w3.org/2005/08/addressing" ` +
		`xmlns:tt="http://www.onvif.org/ver10/schema">` +
		`<s:Header><wsa:Action>` + action + `</wsa:Action>` +
		`<wsa:MessageID>` + messageID + `</wsa:MessageID>` +
		`<wsa:To>` + xmlEscape(endpoint) + `</wsa:To>` +
		`<wsa:ReplyTo><wsa:Address>http://www.w3.org/2005/08/addressing/anonymous</wsa:Address></wsa:ReplyTo>` +
		refs.String() + a.securityHeader() + `</s:Header>` +
		`<s:Body>` + body + `</s:Body></s:Envelope>`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(envelope))
	if err != nil {
		return nil, errors.New("构造 ONVIF 请求失败")
	}
	req.Header.Set("Content-Type", `application/soap+xml; charset=utf-8; action="`+action+`"`)
	resp, err := a.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("ONVIF 连接失败或请求超时")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, model.ErrInvalidCredentials
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return nil, model.ErrUnsupported
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxSOAPResponse+1))
	if err != nil || len(payload) > maxSOAPResponse {
		return nil, errors.New("ONVIF 响应读取失败或过大")
	}
	type soapEnvelope struct {
		XMLName xml.Name `xml:"Envelope"`
		Body    struct {
			Fault    *onvifFault
			Response onvifResponse `xml:",any"`
		}
	}
	var envelopeResponse soapEnvelope
	err = xml.Unmarshal(payload, &envelopeResponse)
	// Some cameras serialize boolean TopicSet attributes without quotes.
	// Relax only the metadata probe. Never reuse a partially decoded envelope
	// or relax authentication, service discovery, controls or actual alerts.
	var syntax *xml.SyntaxError
	if action == getEventProperties && errors.As(err, &syntax) && strings.Contains(syntax.Msg, "unquoted") {
		dec := xml.NewDecoder(bytes.NewReader(payload))
		dec.Strict = false
		envelopeResponse = soapEnvelope{}
		err = dec.Decode(&envelopeResponse)
	}
	if err == nil && envelopeResponse.Body.Fault != nil {
		return nil, envelopeResponse.Body.Fault.err()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("ONVIF 返回状态码 %d", resp.StatusCode)
	}
	if err != nil {
		return nil, errors.New("ONVIF 响应格式无效")
	}
	operation := strings.TrimSuffix(action[strings.LastIndex(action, "/")+1:], "Request")
	if envelopeResponse.Body.Response.XMLName.Local != operation+"Response" {
		return nil, errors.New("ONVIF 未返回期望的操作响应")
	}
	return &envelopeResponse.Body.Response, nil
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
		`<wsse:Security s:mustUnderstand="true" xmlns:wsse="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd" xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">`+
			`<wsse:UsernameToken><wsse:Username>%s</wsse:Username>`+
			`<wsse:Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">%s</wsse:Password>`+
			`<wsse:Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">%s</wsse:Nonce>`+
			`<wsu:Created>%s</wsu:Created></wsse:UsernameToken></wsse:Security>`,
		xmlEscape(a.username), xmlEscape(digest), xmlEscape(nonce), xmlEscape(created))
}

func xmlEscape(value string) string {
	var buffer bytes.Buffer
	_ = xml.EscapeText(&buffer, []byte(value))
	return buffer.String()
}
