package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// go2rtc 使用全局登录状态，仅允许串行提交账号、图形验证码和二次验证。
var xiaomiLoginMu sync.Mutex

var (
	errXiaomiRelay    = errors.New("本机小米服务不可用，请检查 go2rtc 配置")
	errXiaomiLogin    = errors.New("小米登录失败，请检查账号或重新验证")
	errXiaomiAccounts = errors.New("小米账号列表不可用")
	errXiaomiDevices  = errors.New("小米设备列表不可用")
	xiaomiAccountID   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	xiaomiDeviceField = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
	xiaomiMaskedPhone = regexp.MustCompile(`^\+?[0-9 -]{0,8}\*{2,16}[0-9 -]{0,5}$`)
	xiaomiMaskedEmail = regexp.MustCompile(`^[a-zA-Z0-9._+-]{0,5}\*{2,32}[a-zA-Z0-9._+-]{0,5}@[a-zA-Z0-9.-]{1,64}\.[a-zA-Z]{2,24}$`)
)

// 复用核心的白名单传输层，禁止重定向携带登录表单。原始错误可能含 URL 或账号。
func (s *Server) xiaomiUpstream(ctx context.Context, method string, query, form url.Values) (int, []byte, error) {
	client := s.hub.go2rtc
	if client == nil || client.HTTP == nil {
		return 0, nil, errXiaomiRelay
	}
	endpoint, err := url.Parse(client.BaseURL)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.User != nil ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" ||
		(!strings.EqualFold(endpoint.Hostname(), "localhost") && !net.ParseIP(endpoint.Hostname()).IsLoopback()) {
		return 0, nil, errXiaomiRelay
	}
	endpoint = endpoint.JoinPath("api/xiaomi")
	endpoint.RawQuery = query.Encode()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
	if err != nil {
		return 0, nil, errXiaomiRelay
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	httpClient := *client.HTTP
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, errXiaomiRelay
	}
	defer resp.Body.Close()
	// 只读取向导需要的 JSON。其他响应包括登录成功正文和错误详情均不转发。
	if (method == http.MethodPost && resp.StatusCode != http.StatusUnauthorized) ||
		(method == http.MethodGet && resp.StatusCode != http.StatusOK) {
		return resp.StatusCode, nil, nil
	}
	const limit = 1 << 20
	payload, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(payload) > limit {
		return 0, nil, errXiaomiRelay
	}
	return resp.StatusCode, payload, nil
}

// 与本地 go2rtc 的 GetBaseURL 一致。空字符串和 cn 均使用中国大陆服务。
func validXiaomiRegion(region string) bool {
	switch region {
	case "", "cn", "de", "i2", "in", "ru", "sg", "tw", "us":
		return true
	}
	return false
}

// []byte 由 JSON 编解码器按 base64 转换，前端再以 PNG 展示。
// 仅保留已掩码的提示。其他联系方式只提示用户需要验证。
type xiaomiChallenge struct {
	Captcha     []byte `json:"captcha,omitempty"`
	VerifyPhone string `json:"verify_phone,omitempty"`
	VerifyEmail string `json:"verify_email,omitempty"`
	Verify      bool   `json:"verify,omitempty"`
}

func sanitizeXiaomiChallenge(payload []byte) (xiaomiChallenge, bool) {
	var c xiaomiChallenge
	if err := json.Unmarshal(payload, &c); err != nil {
		return xiaomiChallenge{}, false
	}
	if c.VerifyPhone != "" && !xiaomiMaskedPhone.MatchString(c.VerifyPhone) {
		c.VerifyPhone = ""
		c.Verify = true
	}
	if c.VerifyEmail != "" && !xiaomiMaskedEmail.MatchString(c.VerifyEmail) {
		c.VerifyEmail = ""
		c.Verify = true
	}
	return c, len(c.Captcha) != 0 || c.VerifyPhone != "" || c.VerifyEmail != "" || c.Verify
}

func (s *Server) handleXiaomiLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	var body struct {
		Account  string `json:"account"`
		Username string `json:"username"`
		Password string `json:"password"`
		Captcha  string `json:"captcha"`
		Verify   string `json:"verify"`
		Region   string `json:"region"`
	}
	if err := decodeJSON(r, &body); err != nil || !validXiaomiRegion(body.Region) {
		writeError(w, http.StatusBadRequest, errors.New("小米登录参数无效"))
		return
	}
	account := body.Account
	if account == "" {
		account = body.Username
	}
	// 图形验证和短信验证必须单独提交，不能重发账号密码。
	form := url.Values{}
	switch {
	case strings.TrimSpace(body.Captcha) != "":
		form.Set("captcha", body.Captcha)
	case strings.TrimSpace(body.Verify) != "":
		form.Set("verify", body.Verify)
	case strings.TrimSpace(account) != "" && strings.TrimSpace(body.Password) != "":
		form.Set("username", account)
		form.Set("password", body.Password)
	default:
		writeError(w, http.StatusBadRequest, errors.New("缺少账号或凭据"))
		return
	}

	xiaomiLoginMu.Lock()
	defer xiaomiLoginMu.Unlock()
	status, payload, err := s.xiaomiUpstream(r.Context(), http.MethodPost, nil, form)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	switch status {
	case http.StatusOK:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "region": body.Region})
		return
	case http.StatusUnauthorized:
		if challenge, ok := sanitizeXiaomiChallenge(payload); ok {
			writeJSON(w, http.StatusUnauthorized, challenge)
			return
		}
	}
	writeError(w, http.StatusBadGateway, errXiaomiLogin)
}

// 仅接受账号 ID 数组，限制一次查询产生的设备列表请求数量。
func (s *Server) xiaomiAccountIDs(ctx context.Context) ([]string, error) {
	status, payload, err := s.xiaomiUpstream(ctx, http.MethodGet, nil, nil)
	if err != nil {
		return nil, err
	}
	var ids []string
	if status != http.StatusOK || json.Unmarshal(payload, &ids) != nil || ids == nil || len(ids) > 64 {
		return nil, errXiaomiAccounts
	}
	for _, id := range ids {
		if !xiaomiAccountID.MatchString(id) {
			return nil, errXiaomiAccounts
		}
	}
	return ids, nil
}

func (s *Server) handleXiaomiAccounts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	ids, err := s.xiaomiAccountIDs(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, ids)
}

type xiaomiDeviceView struct {
	UserID    string `json:"user_id"`
	Region    string `json:"region"`
	IP        string `json:"ip"`
	DID       string `json:"did"`
	Model     string `json:"model"`
	Name      string `json:"name"`
	StreamURL string `json:"stream_url"`
}

// 上游流地址可能包含运行时附加的认证材料。仅由设备表单必需字段重建地址。
func xiaomiDeviceFromSource(userID, region, name, raw string) (xiaomiDeviceView, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "xiaomi" || u.User == nil || u.User.Username() != userID ||
		u.Path != "" || u.Port() != "" {
		return xiaomiDeviceView{}, false
	}
	srcRegion, _ := u.User.Password()
	if srcRegion != region {
		return xiaomiDeviceView{}, false
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
		return xiaomiDeviceView{}, false
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(query["did"]) != 1 || len(query["model"]) != 1 {
		return xiaomiDeviceView{}, false
	}
	did, model := query.Get("did"), query.Get("model")
	if !xiaomiDeviceField.MatchString(did) || !xiaomiDeviceField.MatchString(model) {
		return xiaomiDeviceView{}, false
	}
	host := ip.String()
	if ip.To4() == nil {
		host = "[" + host + "]"
	}
	source := url.URL{
		Scheme: "xiaomi", User: url.UserPassword(userID, region), Host: host,
		RawQuery: url.Values{"did": {did}, "model": {model}}.Encode(),
	}
	return xiaomiDeviceView{
		UserID: userID, Region: region, Name: name, IP: ip.String(), DID: did, Model: model, StreamURL: source.String(),
	}, true
}

func (s *Server) handleXiaomiDevices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	region := strings.TrimSpace(r.URL.Query().Get("region"))
	if !validXiaomiRegion(region) {
		writeError(w, http.StatusBadRequest, errors.New("小米设备地区无效"))
		return
	}
	userIDs, err := s.xiaomiAccountIDs(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	devices := make([]xiaomiDeviceView, 0)
	for _, userID := range userIDs {
		query := url.Values{"id": {userID}}
		if region != "" {
			query.Set("region", region)
		}
		status, payload, err := s.xiaomiUpstream(r.Context(), http.MethodGet, query, nil)
		if err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		if status == http.StatusNotFound {
			// go2rtc 在该账号下没有可用摄像头时返回 404。
			continue
		}
		var response struct {
			Sources []struct {
				Name string `json:"name"`
				URL  string `json:"url"`
			} `json:"sources"`
		}
		if status != http.StatusOK || json.Unmarshal(payload, &response) != nil || response.Sources == nil {
			writeError(w, http.StatusBadGateway, errXiaomiDevices)
			return
		}
		for _, source := range response.Sources {
			if view, ok := xiaomiDeviceFromSource(userID, region, source.Name, source.URL); ok {
				devices = append(devices, view)
			}
		}
	}
	writeJSON(w, http.StatusOK, devices)
}
