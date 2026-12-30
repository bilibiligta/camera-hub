package api

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestFaceGalleryAccess(t *testing.T) {
	t.Setenv("CAMERA_HUB_EVENT_PASSWORD", testPassword+"-event")
	t.Setenv("CAMERA_HUB_VISION_SOCKET", "")
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	admin := adminHeader(t, auth)
	event, _, _, err := auth.Login("event", testPassword+"-event")
	if err != nil {
		t.Fatal(err)
	}
	const route = "/api/v1/face-gallery"
	for _, tc := range []struct {
		method, path, token string
		code                int
	}{
		{"GET", route, "", 401}, {"GET", route, "Bearer " + event, 403}, {"GET", route, admin, 503},
		{"DELETE", route + "?id=../test", admin, 400}, {"POST", route, admin, 400}, {"PUT", route, admin, 405},
	} {
		w := doRequest(t, s, tc.method, tc.path, tc.token, "")
		if w.Code != tc.code {
			t.Fatalf("unexpected status %d, want %d", w.Code, tc.code)
		}
	}
}

func TestFaceGalleryIPC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Skip("unix socket unavailable")
	}
	defer ln.Close()
	t.Setenv("CAMERA_HUB_VISION_SOCKET", path)
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField("name", "fixture")
	f, _ := form.CreateFormFile("photo", "ignored.png")
	if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	_ = form.Close()
	done := make(chan bool, 1)
	go func() {
		c, e := ln.Accept()
		if e != nil {
			done <- false
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(4 * time.Second))
		var prefix [9]byte
		if _, e = io.ReadFull(c, prefix[:]); e != nil || string(prefix[:5]) != "CHG1!" {
			done <- false
			return
		}
		var h []any
		if json.NewDecoder(io.LimitReader(c, int64(binary.BigEndian.Uint32(prefix[5:])))).Decode(&h) != nil || len(h) != 3 || h[0] != "POST" || h[1] != "fixture" {
			done <- false
			return
		}
		if _, e = io.CopyN(io.Discard, c, int64(h[2].(float64))); e != nil {
			done <- false
			return
		}
		_, e = io.WriteString(c, `{"ready":true,"entries":[],"models":{"yunet":true},"feature":"secret"}`)
		done <- e == nil
	}()
	r := httptest.NewRequest("POST", "/api/v1/face-gallery", &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	r.Header.Set("Authorization", adminHeader(t, auth))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || bytes.Contains(w.Body.Bytes(), []byte("secret")) || w.Header().Get("Cache-Control") != "private, no-store" || !<-done {
		t.Fatalf("gallery integration failed: %d", w.Code)
	}
}
