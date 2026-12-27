package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalModelManagement(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	admin := adminHeader(t, auth)
	dir := t.TempDir()
	t.Setenv("CAMERA_HUB_VISION_MODELS", dir)
	t.Setenv("CAMERA_HUB_VISION_WORKER", "")
	const endpoint = "/api/v1/local-models"
	if w := doRequest(t, s, "GET", endpoint, "", ""); w.Code != 401 {
		t.Fatal("unprotected model list")
	}
	if w := doRequest(t, s, "GET", endpoint, admin, ""); w.Code != 200 || bytes.Contains(w.Body.Bytes(), []byte(dir)) || !bytes.Contains(w.Body.Bytes(), []byte("yunet")) {
		t.Fatal("invalid model list")
	}
	post := func(role string, data []byte, status int) {
		t.Helper()
		req := httptest.NewRequest("POST", endpoint+"?role="+role, bytes.NewReader(data))
		req.Header.Set("Authorization", admin)
		req.Header.Set("Content-Type", "application/octet-stream")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("model %s: status %d", role, w.Code)
		}
	}
	post("../invalid", nil, 400)
	post("yunet", nil, 400)
	post("yunet", []byte("invalid model"), 422)
	post("cover", []byte("invalid model"), 422)
	post("yunet", make([]byte, (4<<20)+1), http.StatusRequestEntityTooLarge)
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Fatal("rejected file retained")
	}
	if src := os.Getenv("CAMERA_HUB_TEST_FACE_MODELS"); src != "" {
		for _, m := range localModels[:2] {
			data, err := os.ReadFile(filepath.Join(src, m.Filename))
			if err != nil {
				t.Fatal("optional model missing")
			}
			post(m.Role, data, 201)
			post(m.Role, data, 409)
		}
	}
}

func TestImportNeverReplacesModel(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	b := []byte("test model bytes")
	hash := sha256.Sum256(b)
	m := localModel{Filename: "fixture.onnx", digest: hex.EncodeToString(hash[:]), Limit: 100}
	for _, code := range []int{201, 409} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/octet-stream")
		importModel(w, req, root, m)
		if w.Code != code {
			t.Fatalf("got %d", w.Code)
		}
	}
	if data, err := root.ReadFile(m.Filename); err != nil || !bytes.Equal(data, b) {
		t.Fatal("model bytes lost")
	}
}
