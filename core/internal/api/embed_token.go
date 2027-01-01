package api

// 嵌入令牌（Embed Token）鉴权：供 Home Assistant 等外部自动化以
// "专用令牌 + 来源 IP 白名单 + 功能白名单 + 设备范围"调用受限摄像头能力。
//
// 安全边界（务必保持）：
//  1. 令牌是 crypto/rand 生成的 256bit 随机值（64 位 hex），只在创建响应中回显一次明文；
//     落盘只存 sha256(盐||令牌) 摘要，绝不保存/记录明文，沿用平台"零明文"风格。
//  2. 令牌绑定 features / ip_allowlist / device_ids / expires_at，任一不满足即拒绝。
//     功能被屏蔽与设备越权统一返回 403，不存在"降级放行"的路径。
//  3. 摘要校验遍历全部令牌并做常量时间比较，不 early-exit，避免时序侧信道探测令牌前缀。
//  4. 来源 IP 只取 TCP 对端 r.RemoteAddr，绝不信任 X-Forwarded-For 等客户端可控头，
//     杜绝伪造来源 IP 绕过白名单（HA 与平台同机/同内网时尤为关键）。
//  5. 持有令牌只代表"鉴权通过"，不代表可以绕过物理安全：PTZ/对讲仍走 control 层
//     PTZController / TalkController，SafetyState（一键安全停）与时长上限照常生效。
//  6. 持久化目录 0700、文件 0600，原子写（tmp + rename），与设备/账号文件同规格。

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 功能白名单取值。前端卡片按这些名称决定展示哪些能力块。
const (
	EmbedFeatureStatus          = "status" // 只读平台状态及授权设备汇总
	EmbedFeatureRecordControl   = "record_control"
	EmbedFeatureAnalysisControl = "analysis_control"
	EmbedFeatureLive            = "live"   // 实时画面（设备列表 / 流地址）
	EmbedFeaturePTZ             = "ptz"    // 云台转动
	EmbedFeatureTalk            = "talk"   // 对讲
	EmbedFeatureRecord          = "record" // 录像列表查看
	EmbedFeatureAlgo            = "algo"   // 算法事件
	EmbedFeatureAlarm           = "alarm"  // 告警事件
)

// validEmbedFeatures 是允许写入令牌的功能集合。未知功能一律拒绝，防止拼写错误变成"全放行"。
var validEmbedFeatures = map[string]struct{}{
	EmbedFeatureStatus: {}, EmbedFeatureRecordControl: {}, EmbedFeatureAnalysisControl: {}, EmbedFeatureLive: {}, EmbedFeaturePTZ: {}, EmbedFeatureTalk: {},
	EmbedFeatureRecord: {}, EmbedFeatureAlgo: {}, EmbedFeatureAlarm: {},
}

// embedTokenHashPrefix 是摘要格式前缀：sha256$<16字节盐hex>$<32字节摘要hex>。
// 令牌本身是 256bit 高熵随机值，单轮加盐 SHA-256 即足够；不做 PBKDF2 是为了让
// 高频自动化请求不产生不必要的 CPU 开销（账号密码才用 PBKDF2）。
const embedTokenHashPrefix = "sha256"

// defaultEmbedTokenFile 是嵌入令牌文件的默认落盘位置。
// HAOS 加载项会把它挂载到 /data，使状态在重启后保留且权限受控。
const defaultEmbedTokenFile = "/data/camera-hub/embed_tokens.json"

// EmbedToken 是持久化的嵌入令牌记录。TokenHash 只存摘要，不存明文。
type EmbedToken struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	TokenHash   string    `json:"token_hash"`
	Features    []string  `json:"features"`
	IPAllowlist []string  `json:"ip_allowlist"`
	DeviceIDs   []string  `json:"device_ids"` // 空数组表示不限制设备范围
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at,omitempty"` // 零值表示永不过期
	Revoked     bool      `json:"revoked"`
}

// EmbedTokenView 是列表接口对外可见的安全视图：刻意不含 TokenHash，
// 避免摘要被离线下暴力破解或误当作令牌使用。
type EmbedTokenView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Features    []string  `json:"features"`
	IPAllowlist []string  `json:"ip_allowlist"`
	DeviceIDs   []string  `json:"device_ids"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at,omitempty"`
	Revoked     bool      `json:"revoked"`
}

// embedTokenFile 是令牌文件的落盘结构。
type embedTokenFile struct {
	Tokens []EmbedToken `json:"tokens"`
}

// embedCheckResult 是校验细分结果，用于把"鉴权失败"与"功能被屏蔽"映射成不同 HTTP 状态码。
type embedCheckResult int

const (
	embedCheckOK            embedCheckResult = iota // 校验通过
	embedCheckBadToken                              // 令牌不存在/摘要不匹配 → 401
	embedCheckIPDenied                              // 来源 IP 不在白名单 → 401（与坏令牌同档，减少信息泄露）
	embedCheckRevoked                               // 已撤销 → 401
	embedCheckExpired                               // 已过期 → 401
	embedCheckFeatureDenied                         // 功能被屏蔽 → 403
	embedCheckDeviceDenied                          // 设备不在授权范围 → 403
)

// EmbedTokenManager 管理令牌的生成、校验、撤销与持久化。
// 所有写操作持写锁，校验持读锁；摘要比较对全部令牌执行，避免 early-exit 时序差。
type EmbedTokenManager struct {
	mu        sync.RWMutex
	path      string
	tokens    map[string]EmbedToken // key: 令牌 ID
	dummySalt []byte                // 空匹配时的等价哑盐，抹平"令牌不存在"的时序差
	dummyHash []byte
}

// NewEmbedTokenManager 构造令牌管理器并加载已有令牌文件。
// path 为空或占位符时回退到默认 /data 路径；文件不存在视为"尚无令牌"，不报错。
func NewEmbedTokenManager(path string) (*EmbedTokenManager, error) {
	path = strings.TrimSpace(path)
	if path == "" || strings.HasPrefix(path, "<") {
		path = defaultEmbedTokenFile
	}
	m := &EmbedTokenManager{
		path:      path,
		tokens:    make(map[string]EmbedToken),
		dummySalt: make([]byte, 16),
		dummyHash: make([]byte, sha256.Size),
	}
	// 哑值用随机源生成；即使随机失败也保留零值（仅影响时序抹平，不影响正确性）。
	if salt, err := randomBytes(16); err == nil {
		m.dummySalt = salt
	}
	m.dummyHash = tokenDigest(m.dummySalt, "dummy-embed-token")
	if err := m.loadLocked(); err != nil {
		return nil, err
	}
	return m, nil
}

// tokenDigest 计算 sha256(盐 || 令牌明文)。令牌是高熵随机值，单轮加盐摘要足够。
func tokenDigest(salt []byte, token string) []byte {
	h := sha256.New()
	_, _ = h.Write(salt)
	_, _ = h.Write([]byte(token))
	return h.Sum(nil)
}

// parseTokenHash 解析 sha256$<salt-hex>$<hash-hex>，返回盐与期望摘要。
func parseTokenHash(stored string) (salt, want []byte, ok bool) {
	parts := strings.Split(stored, "$")
	if len(parts) != 3 || parts[0] != embedTokenHashPrefix {
		return nil, nil, false
	}
	salt, err := hex.DecodeString(parts[1])
	if err != nil || len(salt) < 16 {
		return nil, nil, false
	}
	want, err = hex.DecodeString(parts[2])
	if err != nil || len(want) != sha256.Size {
		return nil, nil, false
	}
	return salt, want, true
}

// loadLocked 从令牌文件加载记录。构造期单线程调用，无需加锁。
// 摘要格式非法或 ID 为空的记录直接跳过，避免损坏文件导致服务不可用。
func (m *EmbedTokenManager) loadLocked() error {
	data, err := os.ReadFile(m.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取嵌入令牌文件失败: %w", err)
	}
	var stored embedTokenFile
	if err := json.Unmarshal(data, &stored); err != nil {
		return fmt.Errorf("解析嵌入令牌文件失败: %w", err)
	}
	for _, token := range stored.Tokens {
		if strings.TrimSpace(token.ID) == "" {
			continue
		}
		if _, _, ok := parseTokenHash(token.TokenHash); !ok {
			continue
		}
		m.tokens[token.ID] = token
	}
	return nil
}

// persistLocked 原子化写入令牌文件（0600，父目录 0700）。调用方须持写锁。
// 与 deviceStore.save 同规格：先写临时文件再 rename，避免崩溃留下半截 JSON。
func (m *EmbedTokenManager) persistLocked() error {
	stored := embedTokenFile{Tokens: make([]EmbedToken, 0, len(m.tokens))}
	for _, token := range m.tokens {
		stored.Tokens = append(stored.Tokens, token)
	}
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(m.path); dir != "." {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return fmt.Errorf("创建嵌入令牌目录失败: %w", err)
		}
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("写入嵌入令牌文件失败: %w", err)
	}
	if err := os.Rename(tmp, m.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("提交嵌入令牌文件失败: %w", err)
	}
	// Windows 下 os.Chmod 可能受 ACL 影响而失败，不把它当作致命错误。
	_ = os.Chmod(m.path, 0600)
	return nil
}

// normalizeFeatures 校验并去重功能列表；空列表或未知功能一律拒绝。
func normalizeFeatures(features []string) ([]string, error) {
	out := make([]string, 0, len(features))
	seen := make(map[string]struct{}, len(features))
	for _, raw := range features {
		feature := strings.ToLower(strings.TrimSpace(raw))
		if feature == "" {
			continue
		}
		if _, ok := validEmbedFeatures[feature]; !ok {
			return nil, fmt.Errorf("未知功能: %s", raw)
		}
		if _, exists := seen[feature]; exists {
			continue
		}
		seen[feature] = struct{}{}
		out = append(out, feature)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("至少需要一个功能")
	}
	return out, nil
}

// normalizeIPAllowlist 校验并去重来源 IP / CIDR 白名单。
// 强制非空：没有白名单的令牌等于"任意来源可用"，与锁定设计冲突，必须显式配置。
func normalizeIPAllowlist(entries []string) ([]string, error) {
	out := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		// 校验合法性：必须是精确 IP 或 CIDR 网段。
		if _, _, err := net.ParseCIDR(entry); err != nil && net.ParseIP(entry) == nil {
			return nil, fmt.Errorf("非法的 IP 白名单项: %s", entry)
		}
		if _, exists := seen[entry]; exists {
			continue
		}
		seen[entry] = struct{}{}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("来源 IP 白名单不能为空")
	}
	return out, nil
}

// normalizeDeviceIDs 去重设备范围；空数组表示不限制（仍受 feature 与 IP 白名单约束）。
func normalizeDeviceIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// Create 生成一枚新令牌。返回 (ID, 明文令牌, error)。
// 明文仅在此处返回一次，之后任何接口都不再回显；落盘前先完成全部校验。
// ttl <= 0 表示永不过期；大于 0 时按当前时间加上 ttl。
func (m *EmbedTokenManager) Create(name string, features, ipAllowlist, deviceIDs []string, ttl time.Duration) (string, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", "", fmt.Errorf("令牌名称不能为空")
	}
	if len(name) > 128 {
		return "", "", fmt.Errorf("令牌名称过长")
	}
	features, err := normalizeFeatures(features)
	if err != nil {
		return "", "", err
	}
	ipAllowlist, err = normalizeIPAllowlist(ipAllowlist)
	if err != nil {
		return "", "", err
	}
	deviceIDs = normalizeDeviceIDs(deviceIDs)

	// 256bit 令牌明文：32 字节随机数的 hex 表示（64 字符）。
	raw, err := randomBytes(32)
	if err != nil {
		return "", "", err
	}
	plain := hex.EncodeToString(raw)
	// ID 用独立随机值，避免与令牌明文产生关联。
	idRaw, err := randomBytes(12)
	if err != nil {
		return "", "", err
	}
	id := "et-" + hex.EncodeToString(idRaw)
	salt, err := randomBytes(16)
	if err != nil {
		return "", "", err
	}
	tokenHash := fmt.Sprintf("%s$%s$%s", embedTokenHashPrefix,
		hex.EncodeToString(salt), hex.EncodeToString(tokenDigest(salt, plain)))

	now := time.Now()
	token := EmbedToken{
		ID:          id,
		Name:        name,
		TokenHash:   tokenHash,
		Features:    features,
		IPAllowlist: ipAllowlist,
		DeviceIDs:   deviceIDs,
		CreatedAt:   now,
	}
	if ttl > 0 {
		token.ExpiresAt = now.Add(ttl)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens[id] = token
	// 必须先落盘成功；失败时回滚内存写入，避免出现"内存有令牌但重启后消失"的不一致。
	if err := m.persistLocked(); err != nil {
		delete(m.tokens, id)
		return "", "", err
	}
	return id, plain, nil
}

// Revoke 撤销令牌（逻辑删除，保留记录供审计）。撤销后立即失效。
func (m *EmbedTokenManager) Revoke(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	token, ok := m.tokens[id]
	if !ok {
		return fmt.Errorf("令牌不存在: %s", id)
	}
	token.Revoked = true
	m.tokens[id] = token
	return m.persistLocked()
}

// List 返回所有令牌的安全视图（不含摘要，更不含明文），按创建时间升序。
func (m *EmbedTokenManager) List() []EmbedTokenView {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]EmbedTokenView, 0, len(m.tokens))
	for _, token := range m.tokens {
		out = append(out, EmbedTokenView{
			ID:          token.ID,
			Name:        token.Name,
			Features:    append([]string(nil), token.Features...),
			IPAllowlist: append([]string(nil), token.IPAllowlist...),
			DeviceIDs:   append([]string(nil), token.DeviceIDs...),
			CreatedAt:   token.CreatedAt,
			ExpiresAt:   token.ExpiresAt,
			Revoked:     token.Revoked,
		})
	}
	sortEmbedTokenViews(out)
	return out
}

// sortEmbedTokenViews 稳定排序，便于列表接口输出可预测。
func sortEmbedTokenViews(views []EmbedTokenView) {
	for i := 1; i < len(views); i++ {
		for j := i; j > 0 && views[j].CreatedAt.Before(views[j-1].CreatedAt); j-- {
			views[j], views[j-1] = views[j-1], views[j]
		}
	}
}

// ipAllowed 判断来源 IP 是否命中白名单。白名单项支持精确 IP 与 CIDR。
// 来源 IP 必须是可解析的 IP 字面量；解析失败一律拒绝（fail closed）。
func ipAllowed(allowlist []string, remoteIP string) bool {
	ip := net.ParseIP(remoteIP)
	if ip == nil {
		return false
	}
	for _, entry := range allowlist {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			if network.Contains(ip) {
				return true
			}
			continue
		}
		if candidate := net.ParseIP(entry); candidate != nil && candidate.Equal(ip) {
			return true
		}
	}
	return false
}

// deviceAllowed 判断设备是否在令牌授权范围内。DeviceIDs 为空表示不限制。
// 注意：发现类接口（设备列表/事件列表）在 check 中传空 deviceID，跳过单设备判定，
// 再由上层用本函数对每条结果的 DeviceID 过滤；具体设备接口永远传非空 ID，严格判定。
func deviceAllowed(deviceIDs []string, deviceID string) bool {
	if len(deviceIDs) == 0 {
		return true
	}
	for _, id := range deviceIDs {
		if id == deviceID {
			return true
		}
	}
	return false
}

// featuresAllowed 判断令牌是否拥有任一所需功能。features 为空表示不检查具体功能
// （仅用于"只读发现"类接口；该类接口仍受令牌有效性与设备范围约束）。
func featuresAllowed(granted, required []string) bool {
	if len(required) == 0 {
		return true
	}
	for _, have := range granted {
		for _, need := range required {
			if have == need {
				return true
			}
		}
	}
	return false
}

// check 是校验核心：先对全部令牌做常量时间摘要比较，再依次检查撤销/过期/IP/功能/设备。
// 不 early-exit 比较循环，且无论是否命中都做一次哑哈希比较，抹平时序差。
// 返回 (校验结果, 命中的令牌 ID)；未命中时 ID 为空。
func (m *EmbedTokenManager) check(token, remoteIP string, requiredFeatures []string, deviceID string) (embedCheckResult, string) {
	if token == "" {
		return embedCheckBadToken, ""
	}
	m.mu.RLock()
	var matched *EmbedToken
	anyMatch := 0
	for i := range m.tokens {
		candidate := m.tokens[i]
		salt, want, ok := parseTokenHash(candidate.TokenHash)
		if !ok {
			continue
		}
		got := tokenDigest(salt, token)
		eq := subtle.ConstantTimeCompare(got, want)
		// 只在第一个命中时记住候选；比较本身对所有令牌都执行。
		pick := eq & (anyMatch ^ 1)
		if pick == 1 {
			matched = &candidate
		}
		anyMatch |= eq
	}
	// 哑比较：即使令牌完全不匹配也做一次等价哈希，避免"空表/未命中"路径明显更快。
	_ = subtle.ConstantTimeCompare(tokenDigest(m.dummySalt, token), m.dummyHash)
	m.mu.RUnlock()

	if anyMatch != 1 || matched == nil {
		return embedCheckBadToken, ""
	}
	if matched.Revoked {
		return embedCheckRevoked, matched.ID
	}
	if !matched.ExpiresAt.IsZero() && time.Now().After(matched.ExpiresAt) {
		return embedCheckExpired, matched.ID
	}
	if !ipAllowed(matched.IPAllowlist, remoteIP) {
		return embedCheckIPDenied, matched.ID
	}
	if !featuresAllowed(matched.Features, requiredFeatures) {
		return embedCheckFeatureDenied, matched.ID
	}
	// deviceID 为空表示发现类接口：此处不判定单设备，改由上层对结果逐条过滤。
	if deviceID != "" && !deviceAllowed(matched.DeviceIDs, deviceID) {
		return embedCheckDeviceDenied, matched.ID
	}
	return embedCheckOK, matched.ID
}

// ValidateEmbedToken 按契约校验令牌：撤销/过期/IP/功能/设备范围任一不满足即 false。
// 返回 error 仅用于内部异常；正常拒绝一律 (false, nil)，调用方按业务状态码处理。
// feature 传单个功能名；需要"任一功能"的场景由内部 check 承担。
func (m *EmbedTokenManager) ValidateEmbedToken(token, remoteIP, feature, deviceID string) (bool, error) {
	if m == nil {
		return false, nil
	}
	var required []string
	if feature != "" {
		required = []string{feature}
	}
	result, _ := m.check(token, remoteIP, required, deviceID)
	return result == embedCheckOK, nil
}

// deviceGrants 在同一读锁内获取授权快照，区分全设备范围和失效令牌。
func (m *EmbedTokenManager) deviceGrants(id string) ([]string, []string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	token, ok := m.tokens[id]
	if !ok || token.Revoked || (!token.ExpiresAt.IsZero() && !time.Now().Before(token.ExpiresAt)) {
		return nil, nil, false
	}
	return append([]string(nil), token.DeviceIDs...), append([]string{}, token.Features...), true
}
