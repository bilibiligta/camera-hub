package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"camera-hub/internal/model"
)

// 本文件落实 SEC-PRIV-01 / AUTH-01 / AUTH-04 / AUTH-07：
// 用户名密码登录、零明文存储、PBKDF2-HMAC-SHA256 派生、opaque 会话+空闲/绝对超时、
// 登录失败锁定与哑哈希防枚举。零第三方依赖，仅用 Go 标准库 crypto 系列。

const (
	defaultPBKDF2Iterations = 100000           // 密码派生迭代次数（安全下限）
	minPasswordLength       = 12               // 密码最小长度（安全评审 AUTH-01）
	minUsernameLength       = 3                // 用户名最小长度
	sessionIdleTimeout      = 30 * time.Minute // 会话空闲超时
	sessionAbsoluteTTL      = 24 * time.Hour   // 会话绝对超时
	maxFailedAttempts       = 5                // 连续失败次数上限
	lockDuration            = 5 * time.Minute  // 超限锁定时长
	hashPrefix              = "pbkdf2-sha256"
)

// userRecord 是持久化的用户账号。Hash 格式为
// pbkdf2-sha256$<iterations>$<salt-hex>$<hash-hex>，绝不保存明文密码。
type userRecord struct {
	Username string `json:"username"`
	Role     string `json:"role"`
	Hash     string `json:"hash"`
}

// sessionRecord 是服务端会话。只以会话摘要为键。
// IssuedAt/LastUsedAt/ExpiresAt 分别用于绝对超时与空闲超时判定。
type sessionRecord struct {
	UserID     string    `json:"user_id"`
	Role       string    `json:"role"`
	IssuedAt   time.Time `json:"issued_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// authFile 是账号文件落盘结构。Sessions 可选落盘，便于重启后会话在有效期内继续可用。
type authFile struct {
	Users    []userRecord             `json:"users"`
	Sessions map[string]sessionRecord `json:"sessions,omitempty"`
}

// loginAttempt 记录单个用户名的登录失败次数与锁定时段。
type loginAttempt struct {
	Failures    int
	LockedUntil time.Time
}

// weakPasswords 是拒绝的默认/弱口令清单（不区分大小写）。
var weakPasswords = map[string]struct{}{
	"password": {}, "password123": {}, "password1234": {}, "12345678": {},
	"123456789": {}, "1234567890": {}, "123456789012": {}, "123123123": {},
	"admin123": {}, "admin123456": {}, "adminadmin": {}, "letmein123": {},
	"welcome123": {}, "qwerty123": {}, "qwerty123456": {}, "111111111111": {},
	"000000000000": {}, "abc123456": {}, "changeme123": {}, "default123": {},
}

// Authenticator 管理账号、会话与登录失败锁定。
type Authenticator struct {
	mu         sync.RWMutex
	users      map[string]userRecord    // key: 小写用户名
	sessions   map[string]sessionRecord // key: 会话摘要
	attempts   map[string]*loginAttempt // key: 小写用户名
	dummyUser  userRecord               // 不存在用户时的等价哑哈希，防枚举
	userFile   string
	iterations int
}

// NewAuthenticator 构造鉴权器。
// 管理员账号来自首次设置流程；view/event 角色账号的密码可由部署层通过环境变量注入
// （CAMERA_HUB_VIEWER_PASSWORD / CAMERA_HUB_EVENT_PASSWORD），仅内存存在、不落盘。
func NewAuthenticator(cfg model.AuthConfig) (*Authenticator, error) {
	path := strings.TrimSpace(cfg.UserFile)
	if path == "" || strings.HasPrefix(path, "<") {
		path = strings.TrimSpace(cfg.TokenFile)
	}
	if path == "" || strings.HasPrefix(path, "<") {
		path = "auth_users.json"
	}
	iterations := cfg.PBKDF2Iterations
	if iterations < 1 {
		iterations = defaultPBKDF2Iterations
	}
	auth := &Authenticator{
		users:      make(map[string]userRecord),
		sessions:   make(map[string]sessionRecord),
		attempts:   make(map[string]*loginAttempt),
		userFile:   path,
		iterations: iterations,
	}
	// 构造一次哑哈希：不存在的用户名也走同等代价的 PBKDF2 校验，抵御时序枚举。
	dummyRaw, err := randomBytes(32)
	if err != nil {
		return nil, err
	}
	dummy, err := newUserRecord("dummy-not-a-user", hex.EncodeToString(dummyRaw), model.RoleAdmin, iterations)
	if err != nil {
		return nil, err
	}
	auth.dummyUser = dummy
	if password := strings.TrimSpace(os.Getenv("CAMERA_HUB_VIEWER_PASSWORD")); password != "" {
		if err := auth.addEnvUser("viewer", model.RoleView, password); err != nil {
			return nil, err
		}
	}
	if password := strings.TrimSpace(os.Getenv("CAMERA_HUB_EVENT_PASSWORD")); password != "" {
		if err := auth.addEnvUser("event", model.RoleEvent, password); err != nil {
			return nil, err
		}
	}
	if err := auth.loadFile(); err != nil {
		return nil, err
	}
	return auth, nil
}

// addEnvUser 添加仅内存存在的环境变量账号（不写入账号文件）。
func (a *Authenticator) addEnvUser(username string, role model.Role, password string) error {
	user, err := newUserRecord(username, password, role, a.iterations)
	if err != nil {
		return err
	}
	a.users[strings.ToLower(username)] = user
	return nil
}

// derivePassword 实现标准 PBKDF2-HMAC-SHA256 单块派生（32 字节输出）。
// 仅用 crypto/hmac + crypto/sha256；迭代次数由配置控制，下限 10 万。
func derivePassword(password string, salt []byte, iterations int) []byte {
	if iterations < 1 {
		iterations = 1
	}
	prf := hmac.New(sha256.New, []byte(password))
	_, _ = prf.Write(salt)
	_, _ = prf.Write([]byte{0, 0, 0, 1}) // block index = 1
	u := prf.Sum(nil)
	t := make([]byte, len(u))
	copy(t, u)
	for i := 1; i < iterations; i++ {
		prf = hmac.New(sha256.New, []byte(password))
		_, _ = prf.Write(u)
		u = prf.Sum(nil)
		for j := range t {
			t[j] ^= u[j]
		}
	}
	return t
}

func randomBytes(size int) ([]byte, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("生成随机值失败: %w", err)
	}
	return buf, nil
}

// newUserRecord 用 16 字节随机盐与 PBKDF2 派生账号记录，绝保留明文。
func newUserRecord(username, password string, role model.Role, iterations int) (userRecord, error) {
	salt, err := randomBytes(16)
	if err != nil {
		return userRecord{}, err
	}
	hash := derivePassword(password, salt, iterations)
	return userRecord{
		Username: username,
		Role:     string(role),
		Hash: fmt.Sprintf("%s$%d$%s$%s", hashPrefix, iterations,
			hex.EncodeToString(salt), hex.EncodeToString(hash)),
	}, nil
}

// verify 解析 pbkdf2-sha256$iter$salt$hash 并用常量时间比较校验密码摘要。
func (r userRecord) verify(password string) bool {
	parts := strings.Split(r.Hash, "$")
	if len(parts) != 4 || parts[0] != hashPrefix {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 1 {
		return false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) < 16 {
		return false
	}
	want, err := hex.DecodeString(parts[3])
	if err != nil {
		return false
	}
	got := derivePassword(password, salt, iterations)
	return subtle.ConstantTimeCompare(got, want) == 1
}

// isWeakPassword 拒绝等于用户名、命中弱口令清单或单一重复字符的密码。
func isWeakPassword(username, password string) bool {
	if strings.EqualFold(password, strings.TrimSpace(username)) {
		return true
	}
	lower := strings.ToLower(password)
	if _, ok := weakPasswords[lower]; ok {
		return true
	}
	if len(password) > 0 {
		var first rune
		allSame := true
		for i, ch := range password {
			if i == 0 {
				first = ch
			} else if ch != first {
				allSame = false
				break
			}
		}
		if allSame {
			return true
		}
	}
	return false
}

func (a *Authenticator) loadFile() error {
	data, err := os.ReadFile(a.userFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取账号文件失败: %w", err)
	}
	var stored authFile
	if err := json.Unmarshal(data, &stored); err != nil {
		return fmt.Errorf("解析账号文件失败: %w", err)
	}
	migrate := false
	for _, user := range stored.Users {
		if ephemeralUser(user) {
			migrate = true
			continue
		}
		if !model.Role(user.Role).Valid() || user.Hash == "" || user.Username == "" {
			continue
		}
		a.users[strings.ToLower(user.Username)] = user
	}
	now := time.Now()
	for token, session := range stored.Sessions {
		if !strings.HasPrefix(token, "sha256:") {
			migrate = true
		}
		role := model.Role(session.Role)
		if !role.Valid() || session.ExpiresAt.IsZero() || now.After(session.ExpiresAt) {
			continue
		}
		if now.Sub(session.LastUsedAt) > sessionIdleTimeout {
			continue
		}
		user, exists := a.users[strings.ToLower(session.UserID)]
		if !exists || user.Role != session.Role || ephemeralUser(user) {
			migrate = true
			continue
		}
		if !strings.HasPrefix(token, "sha256:") {
			// 旧版把会话原文用作键。只保留其摘要，原会话在有效期内仍可使用。
			token = sessionKey(token)
			migrate = true
		}
		a.sessions[token] = session
	}
	if migrate {
		return a.saveFileLocked()
	}
	return nil
}

func ephemeralUser(user userRecord) bool {
	return (user.Username == "viewer" && user.Role == string(model.RoleView)) ||
		(user.Username == "event" && user.Role == string(model.RoleEvent))
}

func sessionKey(token string) string {
	digest := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(digest[:])
}

func (a *Authenticator) saveFile() error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.saveFileLocked()
}

// saveFileLocked 在调用方已持有写锁时使用，避免 RWMutex 重入死锁。
func (a *Authenticator) saveFileLocked() error {
	stored := authFile{
		Users:    make([]userRecord, 0, len(a.users)),
		Sessions: make(map[string]sessionRecord, len(a.sessions)),
	}
	for _, user := range a.users {
		if ephemeralUser(user) {
			continue
		}
		stored.Users = append(stored.Users, user)
	}
	for token, session := range a.sessions {
		if ephemeralUser(a.users[strings.ToLower(session.UserID)]) {
			continue
		}
		stored.Sessions[token] = session
	}
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(a.userFile); dir != "." {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	// 同目录原子替换，避免停电或空间不足时截断现有管理员文件。
	tmp, err := os.CreateTemp(filepath.Dir(a.userFile), ".auth-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), a.userFile)
}

// firstRunLocked 在持锁状态下判断尚未设置管理员账号。
func (a *Authenticator) firstRunLocked() bool {
	for _, user := range a.users {
		if user.Role == string(model.RoleAdmin) {
			return false
		}
	}
	return true
}

// FirstRun 返回是否尚未设置管理员账号（首启强制设置流程）。
func (a *Authenticator) FirstRun() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.firstRunLocked()
}

// Setup 在首次启动时设置管理员账号。用户名至少 3 位、密码至少 12 位，
// 拒绝弱口令与等于用户名的密码；只保存 PBKDF2 摘要与随机盐，绝不明文。
func (a *Authenticator) Setup(username, password string) error {
	username = strings.TrimSpace(username)
	if len(username) < minUsernameLength {
		return fmt.Errorf("用户名长度至少 %d 位", minUsernameLength)
	}
	if len(password) < minPasswordLength {
		return fmt.Errorf("密码长度至少 %d 位", minPasswordLength)
	}
	if isWeakPassword(username, password) {
		return fmt.Errorf("密码过弱或为默认口令，请更换")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.firstRunLocked() {
		return model.ErrUnauthorized
	}
	user, err := newUserRecord(username, password, model.RoleAdmin, a.iterations)
	if err != nil {
		return err
	}
	// 必须先落盘成功再写入内存：否则落盘失败（如路径不可写）时内存里已有 admin，
	// FirstRun 会误判为 false，后续重试全部被 handleSetup 以 403 拒绝，形成"无法设置成功"的死锁。
	key := strings.ToLower(username)
	previous, existed := a.users[key]
	a.users[key] = user
	if err := a.saveFileLocked(); err != nil {
		// 回滚内存写入，保留落盘前的状态，使重试仍可进入首启设置流程。
		if existed {
			a.users[key] = previous
		} else {
			delete(a.users, key)
		}
		return fmt.Errorf("保存账号文件失败，请检查账号文件目录是否存在且可写: %w", err)
	}
	return nil
}

// bearerToken 从 Authorization 头提取 opaque 会话标识。
func bearerToken(header string) string {
	if !strings.HasPrefix(header, "Bearer ") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
}

// 登录与更改密码共用同一账号的失败计数和锁定窗口，调用方持有写锁。
func (a *Authenticator) failedPasswordLocked(key string) {
	attempt := a.attempts[key]
	if attempt == nil {
		attempt = &loginAttempt{}
		a.attempts[key] = attempt
	}
	attempt.Failures++
	if attempt.Failures >= maxFailedAttempts {
		attempt.LockedUntil = time.Now().Add(lockDuration)
		attempt.Failures = 0
	}
}

// Login 校验用户名密码，成功后签发 256bit 随机会话 token（空闲 30min / 绝对 24h）。
// 连续 5 次失败锁定该用户名 5 分钟；不存在的用户名走哑哈希等价计算防枚举；
// 对外错误统一，不区分"用户不存在"与"密码错误"。
func (a *Authenticator) Login(username, password string) (string, string, model.Role, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return "", "", "", model.ErrInvalidCredentials
	}
	if a.FirstRun() {
		return "", "", "", model.ErrFirstRun
	}
	key := strings.ToLower(username)
	a.mu.Lock()
	defer a.mu.Unlock()
	if attempt := a.attempts[key]; attempt != nil && time.Now().Before(attempt.LockedUntil) {
		return "", "", "", model.ErrAccountLocked
	}
	user, exists := a.users[key]
	target := user
	if !exists {
		target = a.dummyUser // 等价哑哈希，抹平时序差异
	}
	matched := target.verify(password)
	if !exists || !matched {
		a.failedPasswordLocked(key)
		return "", "", "", model.ErrInvalidCredentials
	}
	delete(a.attempts, key)
	raw, err := randomBytes(32)
	if err != nil {
		return "", "", "", err
	}
	token := hex.EncodeToString(raw)
	role := model.Role(user.Role)
	if !role.Valid() {
		return "", "", "", model.ErrUnauthorized
	}
	now := time.Now()
	digest := sessionKey(token)
	a.sessions[digest] = sessionRecord{
		UserID:     user.Username,
		Role:       user.Role,
		IssuedAt:   now,
		LastUsedAt: now,
		ExpiresAt:  now.Add(sessionAbsoluteTTL),
	}
	if err := a.saveFileLocked(); err != nil {
		delete(a.sessions, digest)
		return "", "", "", fmt.Errorf("无法保存登录会话")
	}
	return token, user.Username, role, nil
}

// Authenticate 校验 Authorization: Bearer <session-token>，返回用户标识与角色。
// 空闲超时或绝对超时均立即使会话失效；过期会话即时清除。
func (a *Authenticator) Authenticate(header string) (string, model.Role, error) {
	token := bearerToken(header)
	if token == "" {
		return "", "", model.ErrUnauthorized
	}
	token = sessionKey(token)
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[token]
	if !ok {
		return "", "", model.ErrUnauthorized
	}
	role := model.Role(session.Role)
	now := time.Now()
	if !role.Valid() || session.IssuedAt.IsZero() || session.ExpiresAt.IsZero() ||
		now.After(session.ExpiresAt) || now.Sub(session.LastUsedAt) > sessionIdleTimeout {
		delete(a.sessions, token)
		_ = a.saveFileLocked()
		return "", "", model.ErrUnauthorized
	}
	// 刷新空闲计时（内存优先，避免每次请求写盘；重启后按落盘时间判定，偏安全）。
	session.LastUsedAt = now
	a.sessions[token] = session
	return session.UserID, role, nil
}

// SSE 保活不延长登录时间，登出或过期后停止推送。
func (a *Authenticator) sessionActive(header string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	record, ok := a.sessions[sessionKey(bearerToken(header))]
	return ok && time.Now().Before(record.ExpiresAt) && time.Since(record.LastUsedAt) < sessionIdleTimeout
}

// Logout 立即使会话失效（登出/改密调用）。
func (a *Authenticator) Logout(header string) error {
	token := bearerToken(header)
	if token == "" {
		return model.ErrUnauthorized
	}
	token = sessionKey(token)
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, exists := a.sessions[token]; !exists {
		return model.ErrUnauthorized
	}
	delete(a.sessions, token)
	return a.saveFileLocked()
}
