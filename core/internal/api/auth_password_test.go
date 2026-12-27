package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"camera-hub/internal/model"
)

func TestChangePasswordHTTP(t *testing.T) {
	t.Setenv("CAMERA_HUB_VIEWER_PASSWORD", testPassword+"-viewer")
	a, path := newTestAuth(t)
	if err := a.Setup("Operator", testPassword); err != nil {
		t.Fatal(err)
	}
	login := func(name, pass string) string {
		t.Helper()
		token, _, _, err := a.Login(name, pass)
		if err != nil {
			t.Fatal("login failed")
		}
		return "Bearer " + token
	}
	one, two := login("operator", testPassword), login("OPERATOR", testPassword)
	viewer := login("viewer", testPassword+"-viewer")
	s := &Server{auth: a}
	handler := s.Handler()
	next := testPassword + "-updated"
	post := func(header, current, replacement string, want int) {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"current_password": current, "new_password": replacement})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password", bytes.NewReader(data))
		req.Header.Set("Authorization", header)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), testPassword) || strings.Contains(w.Body.String(), next) {
			t.Fatalf("status %d, expected %d, or sensitive response", w.Code, want)
		}
	}
	post("", testPassword, next, 401)
	post(viewer, testPassword, next, 403)
	post(one, "", next, 400)
	post(one, "incorrect", next, 400)
	post(one, testPassword, testPassword, 422)
	post(one, testPassword, strings.Repeat("字", 12), 422)
	post(one, testPassword, "过短的新口令", 422)
	post(one, testPassword, "password1234", 422)
	a.userFile = filepath.Join(path, "invalid")
	post(one, testPassword, next, 500)
	a.userFile = path
	if !a.sessionActive(one) || !a.sessionActive(two) {
		t.Fatal("failed write lost sessions")
	}
	post(one, testPassword, next, 200)
	post(two, next, testPassword, 401)
	if !a.sessionActive(viewer) || a.sessionActive(one) || a.sessionActive(two) {
		t.Fatal("rotation did not revoke exactly the administrator's sessions")
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte(testPassword)) || bytes.Contains(data, []byte(bearerToken(one))) {
		t.Fatal("unexpected account storage")
	}
	reloaded, err := NewAuthenticator(model.AuthConfig{UserFile: path, PBKDF2Iterations: 1000})
	if err != nil || reloaded.sessionActive(one) || reloaded.sessionActive(two) {
		t.Fatal("revocation did not survive restart")
	}
	if _, _, _, err := reloaded.Login("Operator", testPassword); !errors.Is(err, model.ErrInvalidCredentials) {
		t.Fatal("old password accepted")
	}
	if _, _, _, err := reloaded.Login("Operator", next); err != nil {
		t.Fatal("new password rejected")
	}
}

func TestChangePasswordConcurrentLogin(t *testing.T) {
	a, _ := newTestAuth(t)
	if err := a.Setup("admin", testPassword); err != nil {
		t.Fatal(err)
	}
	token, _, _, err := a.Login("admin", testPassword)
	if err != nil {
		t.Fatal("login failed")
	}
	issued := make(chan string, 4)
	for range cap(issued) {
		go func() {
			token, _, _, _ := a.Login("admin", testPassword)
			issued <- token
		}()
	}
	if err := a.changePassword("Bearer "+token, testPassword, testPassword+"-updated"); err != nil {
		t.Fatal("rotation failed")
	}
	for range cap(issued) {
		if token := <-issued; token != "" && a.sessionActive("Bearer "+token) {
			t.Fatal("concurrent old-password session survived rotation")
		}
	}
}

func TestChangePasswordSharedLockout(t *testing.T) {
	a, _ := newTestAuth(t)
	if err := a.Setup("admin", testPassword); err != nil {
		t.Fatal(err)
	}
	token, _, _, err := a.Login("admin", testPassword)
	if err != nil {
		t.Fatal("login failed")
	}
	for range maxFailedAttempts {
		if !errors.Is(a.changePassword("Bearer "+token, "incorrect", testPassword+"-new"), errCurrentPassword) {
			t.Fatal("unexpected validation response")
		}
	}
	if !errors.Is(a.changePassword("Bearer "+token, testPassword, testPassword+"-new"), model.ErrAccountLocked) {
		t.Fatal("rotation ignored lockout")
	}
	if _, _, _, err := a.Login("admin", testPassword); !errors.Is(err, model.ErrAccountLocked) {
		t.Fatal("login did not share lockout")
	}
}
