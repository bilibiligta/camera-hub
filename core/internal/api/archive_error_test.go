package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

type deniedArchive struct{ protocol.Adapter }

type timedArchive struct {
	deniedArchive
	calls int
	start time.Time
}

func (a *timedArchive) AnswerArchiveAt(_ context.Context, index int, _ []byte, start time.Time) ([]byte, error) {
	a.calls++
	a.start = start
	if index != 2 {
		return nil, model.ErrNotFound
	}
	return []byte("answer"), nil
}

func TestArchiveStart(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	fake := &timedArchive{}
	s.hub.devices["door"] = &model.Device{ID: "door", Enabled: true, Protocol: model.ProtocolONVIF}
	s.hub.adapters["door"] = fake
	const offer = "v=0\r\nm=video 9 RTP/AVP 96\r\na=recvonly\r\n"
	const path = "/api/v1/devices/door/archive-play?index=2&start="
	const start = "2026-12-26T09:15:27%2B08:00"
	for _, bad := range []string{"", "now", "2026-12-26T09:15:27", start + "&start=" + start, start + "&index=1", "2026-02-30T12:00:00Z", "bad%zz"} {
		if w := doRequest(t, s, "POST", path+bad, header, offer); w.Code != 400 {
			t.Errorf("invalid time returned %d", w.Code)
		}
	}
	if w := doRequest(t, s, "POST", path+start, "", offer); w.Code != 401 || fake.calls != 0 {
		t.Fatal("invalid request reached device")
	}
	if w := doRequest(t, s, "POST", path+start, header, offer); w.Code != 200 || w.Body.String() != "answer" || fake.calls != 1 || fake.start != time.Date(2026, 12, 26, 1, 15, 27, 0, time.UTC) {
		t.Fatalf("wrong timed replay %d %v", w.Code, fake.start)
	}
	s.hub.adapters["door"] = &deniedArchive{}
	if w := doRequest(t, s, "POST", path+start, header, offer); w.Code != 400 {
		t.Fatal("unsupported seek fell back to default playback")
	}
}

func (a *deniedArchive) DeviceArchive(context.Context) (protocol.ArchiveIndex, error) {
	return protocol.ArchiveIndex{}, fmt.Errorf("private_detail: %w", model.ErrInvalidCredentials)
}
func (a *deniedArchive) ReplayArchive(context.Context, int) (string, error) {
	return "", model.ErrInvalidCredentials
}
func (a *deniedArchive) AnswerArchive(context.Context, int, []byte) ([]byte, error) {
	return nil, fmt.Errorf("private_detail: %w", model.ErrInvalidCredentials)
}

func TestArchiveCameraAuthPreservesPlatformLogin(t *testing.T) {
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	header := adminHeader(t, auth)
	s.hub.devices["door"] = &model.Device{ID: "door", Enabled: true, Protocol: model.ProtocolONVIF}
	s.hub.adapters["door"] = &deniedArchive{}
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "archive", ""}, {"GET", "archive-play?index=1", ""},
		{"POST", "archive-play?index=1", "v=0\r\nm=video 9 RTP/AVP 96\r\na=recvonly\r\n"},
	} {
		w := doRequest(t, s, tc.method, "/api/v1/devices/door/"+tc.path, header, tc.body)
		if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "device_auth") || strings.Contains(w.Body.String(), "private_detail") {
			t.Errorf("wrong camera authentication response %d", w.Code)
		}
	}
}
