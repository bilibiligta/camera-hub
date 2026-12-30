package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
)

func TestActivityTracksOnlySuccessfulPreviewAndSession(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	if err := auth.Setup("admin", testPassword); err != nil {
		t.Fatal("setup")
	}
	diagnostics.Operations.Remove(diagnostics.Filter{})
	diagnostics.Clear()
	t.Cleanup(diagnostics.Clear)
	t.Cleanup(func() { diagnostics.Operations.Remove(diagnostics.Filter{}) })
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": testPassword})
	login := doRequest(t, s, "POST", "/api/v1/auth/session", "", string(loginBody))
	var reply struct{ Token string }
	if login.Code != 200 || json.Unmarshal(login.Body.Bytes(), &reply) != nil || reply.Token == "" {
		t.Fatal("login failed")
	}
	header := "Bearer " + reply.Token
	id := "private_fixture"
	s.hub.devices[id] = &model.Device{ID: id, Protocol: model.ProtocolRTSP, Enabled: true}
	s.hub.adapters[id] = &nativePreview{}
	path := "/api/v1/devices/" + id + "/webrtc"
	if doRequest(t, s, http.MethodPost, path, header, "").Code != 400 {
		t.Fatal("bad offer accepted")
	}
	if doRequest(t, s, http.MethodPost, path, header, "v=0\r\nm=video 9 RTP/AVP 96\r\na=recvonly\r\n").Code != 200 {
		t.Fatal("good offer rejected")
	}
	if doRequest(t, s, http.MethodPost, "/api/v1/auth/logout", header, "").Code != 200 {
		t.Fatal("logout failed")
	}
	entries := diagnostics.Operations.Read(diagnostics.Filter{}).Entries
	runtime := diagnostics.Recent()
	if len(runtime) != 1 || runtime[0].Area != "webrtc" || runtime[0].DurationMS == nil ||
		runtime[0].Result != "成功" || !strings.Contains(runtime[0].Error, "SDP") || runtime[0].Action != "" {
		t.Fatal("preview must report one successful negotiation separately from the operation")
	}
	data, _ := json.Marshal(entries)
	debug, _ := json.Marshal(runtime)
	for _, secret := range []string{id, "admin", testPassword, reply.Token} {
		if strings.Contains(string(data), secret) || strings.Contains(string(debug), secret) {
			t.Fatal("sensitive data in activity log")
		}
	}
	if len(entries) != 3 {
		t.Fatalf("expected one login, successful preview and logout, got %d", len(entries))
	}
	for _, action := range []string{"用户登录", "发起观看", "用户退出"} {
		if strings.Count(string(data), action) != 1 {
			t.Fatal("missing or duplicate activity")
		}
	}
}
