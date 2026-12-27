package api

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"camera-hub/internal/model"
)

var (
	errCurrentPassword = errors.New("原密码不正确")
	errSamePassword    = errors.New("新密码不能与原密码相同")
	errWeakPassword    = errors.New("新密码至少 12 个字符，不能使用用户名或弱密码")
	errPasswordSave    = errors.New("平台密码保存失败，请检查账号文件是否可写")
)

// changePassword 在同一写锁内重新校验会话、更换密码和撤销会话。
// 旧密码并发登录只能在改密前签发会话（随即被撤销），或在改密后验证失败。
func (a *Authenticator) changePassword(header, current, next string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[sessionKey(bearerToken(header))]
	now := time.Now()
	if !ok || session.Role != string(model.RoleAdmin) || session.IssuedAt.IsZero() ||
		!now.Before(session.ExpiresAt) || now.Sub(session.LastUsedAt) >= sessionIdleTimeout {
		return model.ErrUnauthorized
	}
	key := strings.ToLower(session.UserID)
	user, ok := a.users[key]
	if !ok || user.Role != session.Role || ephemeralUser(user) {
		return model.ErrUnauthorized
	}
	if attempt := a.attempts[key]; attempt != nil && now.Before(attempt.LockedUntil) {
		return model.ErrAccountLocked
	}
	if !user.verify(current) {
		a.failedPasswordLocked(key)
		return errCurrentPassword
	}
	if current == next {
		return errSamePassword
	}
	if utf8.RuneCountInString(next) < minPasswordLength || isWeakPassword(user.Username, next) {
		return errWeakPassword
	}
	replacement, err := newUserRecord(user.Username, next, model.RoleAdmin, a.iterations)
	if err != nil {
		return errPasswordSave
	}
	previous := a.sessions
	a.sessions = maps.Clone(previous)
	maps.DeleteFunc(a.sessions, func(_ string, record sessionRecord) bool {
		return strings.ToLower(record.UserID) == key
	})
	a.users[key] = replacement
	if err := a.saveFileLocked(); err != nil {
		a.users[key], a.sessions = user, previous
		return errPasswordSave
	}
	delete(a.attempts, key)
	return nil
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("仅支持 POST"))
		return
	}
	if err := requireAdmin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	var body struct {
		Current string `json:"current_password"`
		Next    string `json:"new_password"`
	}
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF || body.Current == "" || body.Next == "" {
		writeError(w, http.StatusBadRequest, errors.New("请填写原密码和新密码"))
		return
	}
	err := s.auth.changePassword(r.Header.Get("Authorization"), body.Current, body.Next)
	switch err {
	case nil:
		writeJSON(w, http.StatusOK, map[string]string{"status": "changed"})
	case errCurrentPassword:
		writeError(w, http.StatusBadRequest, err)
	case errWeakPassword, errSamePassword:
		writeError(w, http.StatusUnprocessableEntity, err)
	case errPasswordSave:
		writeError(w, http.StatusInternalServerError, err)
	default:
		writeError(w, statusForError(err), err)
	}
}
