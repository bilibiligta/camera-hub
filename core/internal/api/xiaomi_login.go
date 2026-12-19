package api

// 小米账号登录代理。
//
// 设计约束：
//  1. 账号/密码/验证码只在本请求内存转发给本地 go2rtc，不落盘、不进日志、不回传明文；
//     登录成功后 go2rtc 自己把 serviceToken 写入其本地 go2rtc.yaml，平台不持有凭据。
//  2. 出站 HTTP 复用 control.NewEgressHTTPClient 构造的严格白名单客户端，禁止绕过。
//  3. go2rtc 的登录是单实例全局状态（包级 auth 变量），同一时刻只能走一个登录流程，
//     因此这里用互斥锁串行化，避免并发登录互相覆盖验证码态势。
//  4. 登录与设备列表查询属于敏感操作，要求管理员人工会话（requireAdmin）。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// xiaomiLoginMu 串行化发往 go2rtc 的登录流程，防止并发登录覆盖服务端验证码态势。
var xiaomiLoginMu sync.Mutex

// xiaomiUpstream 把请求转发到本地 go2rtc，返回状态码、响应体与 Content-Type。
// 只接受 127.0.0.1 一类白名单目标（由注入的 HTTP 客户端强制校验）。
func (s *Server) xiaomiUpstream(ctx context.Context, method, path string, query url.Values, form url.Values) (int, []byte, string, error) {
	client := s.hub.go2rtc
	if client == nil || client.HTTP == nil || strings.TrimSpace(client.BaseURL) == "" {
		return 0, nil, "", fmt.Errorf("go2rtc API 未配置")
	}
	endpoint := strings.TrimRight(client.BaseURL, "/") + path
	if query != nil {
		endpoint += "?" + query.Encode()
	}

	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, nil, "", fmt.Errorf("构造小米请求失败: %w", err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := client.HTTP.Do(req)
	if err != nil {
		return 0, nil, "", fmt.Errorf("调用小米接口失败: %w", err)
	}
	defer resp.Body.Close()
	// go2rtc 的 captcha 是 base64 PNG，1MB 足够；不把上游错误文本直接回传前端。
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, "", fmt.Errorf("读取小米响应失败: %w", err)
	}
	return resp.StatusCode, payload, resp.Header.Get("Content-Type"), nil
}

// handleXiaomiLogin 提供 POST /api/v1/xiaomi/login。
// 账号密码只在内存中转给 go2rtc 的 POST /api/xiaomi，不记录、不持久化。
func (s *Server) handleXiaomiLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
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
	if err := decodeJSON(r, &body); err != nil {
		handleError(w, err)
		return
	}
	account := body.Account
	if account == "" {
		account = body.Username
	}
	// 三步向导：第一步带账号密码；后续验证码/verify 步骤不再重复提交账号密码，
	// 必须允许省略账号，否则会误判为缺少凭据。
	hasPassword := strings.TrimSpace(account) != "" && strings.TrimSpace(body.Password) != ""
	hasCaptcha := strings.TrimSpace(body.Captcha) != ""
	hasVerify := strings.TrimSpace(body.Verify) != ""
	if !hasPassword && !hasCaptcha && !hasVerify {
		writeError(w, http.StatusBadRequest, fmt.Errorf("缺少账号或凭据"))
		return
	}

	// go2rtc 单实例登录态势，必须串行；凭据不进入任何错误文案。
	xiaomiLoginMu.Lock()
	defer xiaomiLoginMu.Unlock()

	form := url.Values{}
	if body.Captcha != "" {
		form.Set("captcha", body.Captcha)
	} else if body.Verify != "" {
		form.Set("verify", body.Verify)
	} else {
		form.Set("username", account)
		form.Set("password", body.Password)
	}
	status, payload, contentType, err := s.xiaomiUpstream(r.Context(), http.MethodPost, "/api/xiaomi", nil, form)
	if err != nil {
		handleError(w, err)
		return
	}
	switch status {
	case http.StatusOK:
		// 成功：go2rtc 已自行保存 serviceToken，平台不返回任何凭据。
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status": "ok",
			"region": body.Region,
		})
	case http.StatusUnauthorized:
		// 需要图形验证码或短信/邮箱验证：原样透传 JSON（captcha 为 base64 PNG）。
		w.Header().Set("Content-Type", contentType)
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write(payload)
	default:
		writeError(w, http.StatusBadGateway, fmt.Errorf("小米登录失败（上游状态码 %d）", status))
	}
}

// handleXiaomiAccounts 提供 GET /api/v1/xiaomi/accounts，返回 go2rtc 已登录的账号 ID 列表。
// 仅用于前端展示与后续设备发现，不含任何 token。
func (s *Server) handleXiaomiAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	status, payload, contentType, err := s.xiaomiUpstream(r.Context(), http.MethodGet, "/api/xiaomi", nil, nil)
	if err != nil {
		handleError(w, err)
		return
	}
	if status != http.StatusOK {
		writeError(w, http.StatusBadGateway, fmt.Errorf("查询小米账号失败（上游状态码 %d）", status))
		return
	}
	w.Header().Set("Content-Type", contentType)
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

// xiaomiDeviceView 是前端"选择设备"向导约定的单条设备结构。
// stream_url 为完整 xiaomi://<userID>:<region>@<ip>?did=<did>&model=<model>，
// 前端可直接填入设备表单，无需用户手拼 URL（这是 fork 能正常拉流的必要条件）。
type xiaomiDeviceView struct {
	UserID    string `json:"user_id"`
	Region    string `json:"region"`
	IP        string `json:"ip"`
	DID       string `json:"did"`
	Model     string `json:"model"`
	Name      string `json:"name"`
	StreamURL string `json:"stream_url"`
}

// handleXiaomiDevices 提供 GET /api/v1/xiaomi/devices?region=<region>。
// 先向 go2rtc 查询已登录账号，再逐账号拉设备列表，归一化为前端数组。
// 不返回任何 token 或明文密码；仅管理员人工会话可用。
func (s *Server) handleXiaomiDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("仅支持 GET"))
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	region := strings.TrimSpace(r.URL.Query().Get("region"))

	// 第一步：GET /api/xiaomi 无 id 参数，返回已登录 userID 字符串数组。
	status, payload, _, err := s.xiaomiUpstream(r.Context(), http.MethodGet, "/api/xiaomi", nil, nil)
	if err != nil {
		handleError(w, err)
		return
	}
	if status != http.StatusOK {
		writeError(w, http.StatusBadGateway, fmt.Errorf("查询小米账号失败（上游状态码 %d）", status))
		return
	}
	var userIDs []string
	if err := json.Unmarshal(payload, &userIDs); err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("解析小米账号列表失败"))
		return
	}

	// 第二步：逐账号取设备。go2rtc 在无设备时返回 404 "no sources"，按空列表处理。
	devices := make([]xiaomiDeviceView, 0)
	for _, userID := range userIDs {
		query := url.Values{}
		query.Set("id", userID)
		if region != "" {
			query.Set("region", region)
		}
		status, payload, _, err := s.xiaomiUpstream(r.Context(), http.MethodGet, "/api/xiaomi", query, nil)
		if err != nil {
			handleError(w, err)
			return
		}
		if status == http.StatusNotFound {
			continue
		}
		if status != http.StatusOK {
			writeError(w, http.StatusBadGateway, fmt.Errorf("查询小米设备失败（上游状态码 %d）", status))
			return
		}
		var response struct {
			Sources []struct {
				Name string `json:"name"`
				URL  string `json:"url"`
			} `json:"sources"`
		}
		if err := json.Unmarshal(payload, &response); err != nil {
			writeError(w, http.StatusBadGateway, fmt.Errorf("解析小米设备列表失败"))
			return
		}
		for _, source := range response.Sources {
			view := xiaomiDeviceView{UserID: userID, Region: region, Name: source.Name, StreamURL: source.URL}
			// go2rtc 已生成完整 xiaomi:// URL，直接用；同时解析出结构化字段供表单回填。
			if parsed, parseErr := url.Parse(source.URL); parseErr == nil {
				if parsed.User != nil {
					view.UserID = parsed.User.Username()
					if parsedRegion, _ := parsed.User.Password(); parsedRegion != "" {
						view.Region = parsedRegion
					}
				}
				view.IP = parsed.Host
				view.DID = parsed.Query().Get("did")
				view.Model = parsed.Query().Get("model")
			}
			devices = append(devices, view)
		}
	}
	writeJSON(w, http.StatusOK, devices)
}
