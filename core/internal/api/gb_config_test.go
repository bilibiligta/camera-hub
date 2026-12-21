package api

import (
	"bytes"
	"camera-hub/internal/model"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestGBPreferencesLifecycle(t *testing.T) {
	base := model.DefaultConfig().GB28181
	path := filepath.Join(t.TempDir(), "gb-server.json")
	s := new(Server)
	if _, err := s.LoadGBPreferences(path, base); err != nil {
		t.Fatal(err)
	}
	disabled := gbView(base)
	enabledBase := base
	enabledBase.Enabled = true
	got, err := disabled.apply(enabledBase)
	if err != nil || got.Enabled {
		t.Fatal("explicitly disabled override was ignored")
	}
	f := gbView(base)
	f.Enabled = true
	f.Port = 5078
	call := func(method string, admin bool) int {
		b, _ := json.Marshal(f)
		r := httptest.NewRequest(method, "/", bytes.NewReader(b))
		if admin {
			r = r.WithContext(withAdmin(r.Context(), "test"))
		}
		w := httptest.NewRecorder()
		s.gbConfig(w, r)
		if bytes.Contains(w.Body.Bytes(), []byte("test-only-key")) {
			t.Fatal("key returned")
		}
		return w.Code
	}
	if call("PUT", false) < 400 || call("PUT", true) != 400 {
		t.Fatal("missing authorization or key accepted")
	}
	base.Password = "test-only-key"
	s.LoadGBPreferences(path, base)
	if call("PUT", true) != 200 {
		t.Fatal("save failed")
	}
	b, err := os.ReadFile(path)
	if err != nil || bytes.Contains(b, []byte(base.Password)) {
		t.Fatal("unsafe persistence")
	}
	info, _ := os.Stat(path)
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("config file permissions: %o", info.Mode().Perm())
	}
	f.Port = 0
	if call("PUT", true) != 400 {
		t.Fatal("invalid edit")
	}
	got, err = s.LoadGBPreferences(path, base)
	if err != nil || got.SIPListen != ":5078" || !got.StrictAuth || got.Password != base.Password || !got.Enabled {
		t.Fatal("reload failed", err)
	}
	if call("DELETE", false) < 400 || call("DELETE", true) != 200 {
		t.Fatal("reset permissions")
	}
	got, err = s.LoadGBPreferences(path, base)
	if err != nil || got.Enabled || got.SIPListen != base.SIPListen {
		t.Fatal("reset failed")
	}
}
