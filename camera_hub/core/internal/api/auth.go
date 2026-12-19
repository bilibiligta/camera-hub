package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"camera-hub/internal/model"
)

// 本文件落实 SEC-PRIV-01：全接口强制鉴权、无默认口令、无硬编码凭据、首次启动强制设置。
// 令牌文件只保存 SHA-256 摘要，不保存明文；文件权限 0600。

type tokenRecord struct {
	Role string `json:"role"`
	Hash string `json:"hash"`
}

type tokenFile struct {
	Tokens map[string]tokenRecord `json:"tokens"`
}

// Authenticator 管理令牌与角色。
type Authenticator struct {
	mu        sync.RWMutex
	records   map[string]tokenRecord
	tokenFile string
}

// NewAuthenticator 构造鉴权器。
// 管理员令牌来自配置（仅 ${ENV_VAR} 注入）；查看/事件令牌来自环境变量。
func NewAuthenticator(cfg model.AuthConfig) (*Authenticator, error) {
	auth := &Authenticator{
		records:   make(map[string]tokenRecord),
		tokenFile: cfg.TokenFile,
	}
	// config.example.yaml 中的 <TOKEN_FILE_PATH> 是占位符，必须回退到安全默认文件名，
	// 否则 Windows 下以 "<...>" 作文件名会直接失败（非法字符）。
	if strings.TrimSpace(auth.tokenFile) == "" || strings.HasPrefix(strings.TrimSpace(auth.tokenFile), "<") {
		auth.tokenFile = "auth_tokens.json"
	}
	if token := strings.TrimSpace(cfg.Token); token != "" {
		auth.records["admin"] = tokenRecord{Role: string(model.RoleAdmin), Hash: hashToken(token)}
	}
	if token := strings.TrimSpace(os.Getenv("CAMERA_HUB_VIEWER_TOKEN")); token != "" {
		auth.records["viewer"] = tokenRecord{Role: string(model.RoleView), Hash: hashToken(token)}
	}
	if token := strings.TrimSpace(os.Getenv("CAMERA_HUB_EVENT_TOKEN")); token != "" {
		auth.records["event"] = tokenRecord{Role: string(model.RoleEvent), Hash: hashToken(token)}
	}
	if err := auth.loadFile(); err != nil {
		return nil, err
	}
	return auth, nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return fmt.Sprintf("%x", sum[:])
}

func (a *Authenticator) loadFile() error {
	data, err := os.ReadFile(a.tokenFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取令牌文件失败: %w", err)
	}
	var stored tokenFile
	if err := json.Unmarshal(data, &stored); err != nil {
		return fmt.Errorf("解析令牌文件失败: %w", err)
	}
	for name, record := range stored.Tokens {
		if model.Role(record.Role).Valid() && record.Hash != "" {
			a.records[name] = record
		}
	}
	return nil
}

func (a *Authenticator) saveFile() error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.saveFileLocked()
}

// saveFileLocked 在调用方已持有锁时使用，避免 RWMutex 重入死锁。
func (a *Authenticator) saveFileLocked() error {
	stored := tokenFile{Tokens: make(map[string]tokenRecord, len(a.records))}
	for name, record := range a.records {
		stored.Tokens[name] = record
	}
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(a.tokenFile); dir != "." {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	return os.WriteFile(a.tokenFile, data, 0600)
}

// FirstRun 返回是否处于首次启动（尚未设置任何令牌）。
func (a *Authenticator) FirstRun() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return len(a.records) == 0
}

// Setup 在首次启动时设置管理员令牌。令牌长度至少 16 位，仅保存摘要。
func (a *Authenticator) Setup(token string) error {
	token = strings.TrimSpace(token)
	if len(token) < 16 {
		return fmt.Errorf("管理员令牌长度不足 16 位")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.records) != 0 {
		return model.ErrUnauthorized
	}
	a.records["admin"] = tokenRecord{Role: string(model.RoleAdmin), Hash: hashToken(token)}
	return a.saveFileLocked()
}

// Authenticate 校验 Bearer 令牌，返回用户标识与角色。
func (a *Authenticator) Authenticate(header string) (string, model.Role, error) {
	if !strings.HasPrefix(header, "Bearer ") {
		return "", "", model.ErrUnauthorized
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if token == "" {
		return "", "", model.ErrUnauthorized
	}
	hash := hashToken(token)
	a.mu.RLock()
	defer a.mu.RUnlock()
	for name, record := range a.records {
		if subtle.ConstantTimeCompare([]byte(hash), []byte(record.Hash)) == 1 {
			return name, model.Role(record.Role), nil
		}
	}
	return "", "", model.ErrUnauthorized
}
