package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"
	bolt "go.etcd.io/bbolt"
)

func TestEventMediaFromAlarm(t *testing.T) {
	feed := syntheticInput(t)
	var source media.Pool
	defer source.Close()
	input, err := source.Open(t.Context(), "shot", func(context.Context) (*media.Input, error) { return feed, nil })
	if err != nil {
		t.Fatal(err)
	}
	s, auth, dir := newTestServer(t)
	defer s.hub.Close()
	hdr := adminHeader(t, auth)
	rejectRelay(t, s.hub)
	cfg := model.DeviceConfig{ID: "shot", Name: "QA", Enabled: true, Protocol: model.ProtocolRTSP, RTSPURL: input.LocalURL()}
	if err := s.hub.AddDevice(withAdmin(t.Context(), "qa"), cfg); err != nil {
		t.Fatal(err)
	}
	s.hub.Start(t.Context())
	now := time.Now().UTC()
	e := model.Event{DeviceID: "shot", Type: model.EventMotion, Timestamp: now}
	s.hub.events <- e
	path := "/api/v1/event-media?device_id=shot&type=motion&at=" + url.QueryEscape(now.Format(time.RFC3339Nano))
	get := func(kind string) int { return doRequest(t, s, "GET", path+"&kind="+kind, hdr, "").Code }
	if w := doRequest(t, s, "GET", path+"&kind=image", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatal("anonymous image access")
	}
	if err := auth.addEnvUser("event", model.RoleEvent, testPassword); err != nil {
		t.Fatal(err)
	}
	token, _, _, err := auth.Login("event", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"image", "recording"} {
		if w := doRequest(t, s, "GET", path+"&kind="+kind, "Bearer "+token, ""); w.Code != http.StatusForbidden {
			t.Fatal("event-only account gained media access")
		}
	}
	until := time.Now().Add(7 * time.Second)
	for get("image") != 200 {
		if time.Now().After(until) {
			t.Fatal("missing event-time image")
		}
		time.Sleep(60 * time.Millisecond)
	}
	w := doRequest(t, s, "GET", path+"&kind=image", hdr, "")
	if _, err := jpeg.DecodeConfig(w.Body); err != nil || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("invalid or cacheable image")
	}
	if get("recording") != 404 {
		t.Fatal("image implied recording permission")
	}
	folder := filepath.Join(dir, "recordings", "shot")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	name := now.Local().Add(-8*time.Second).Format("20060102_150405") + "_ABCDEFGHIJKL_000000.mp4"
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=size=64x64:rate=1:duration=9", "-c:v", "libx264", filepath.Join(folder, name))
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	w = doRequest(t, s, "GET", path+"&kind=recording", hdr, "")
	var ref struct {
		Name   string
		Offset float64
	}
	if json.Unmarshal(w.Body.Bytes(), &ref) != nil || ref.Name != name || ref.Offset < 8 || ref.Offset >= 9 {
		t.Fatalf("wrong event recording offset: %d", w.Code)
	}
	if err := os.Remove(filepath.Join(folder, name)); err != nil {
		t.Fatal(err)
	}
	if get("recording") != 404 {
		t.Fatal("returned a removed recording")
	}
	if get("image") != 200 {
		t.Fatal("lost saved image")
	}
}

func TestEventImageHistoryIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	db, err := openEventHistory(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	var raw bytes.Buffer
	if jpeg.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 12, 8)), nil) != nil {
		t.Fatal("fixture")
	}
	e := model.Event{DeviceID: "one", Type: model.EventMotion, Timestamp: time.Now().UTC()}
	if db.append(e) != nil || db.saveImage(e, raw.Bytes()) != nil {
		t.Fatal("image not saved")
	}
	db.close()
	db, err = openEventHistory(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	if data, err := db.media(e, true); err != nil || !bytes.Equal(data, raw.Bytes()) {
		t.Fatal("image not recovered")
	}
	other := e
	other.DeviceID = "two"
	if db.append(other) != nil {
		t.Fatal("event")
	}
	if _, err := db.media(other, true); err == nil {
		t.Fatal("wrong camera")
	}
	other.Timestamp = e.Timestamp.Add(time.Second)
	if db.append(other) != nil {
		t.Fatal("event")
	}
	if _, err := db.media(e, true); err == nil {
		t.Fatal("retention left image available")
	}
	if err := db.saveImage(other, raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := db.db.Update(func(tx *bolt.Tx) error {
		return trimImages(tx.Bucket(eventImages), other.Timestamp.Add(imageLifetime+time.Second))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.media(other, false); err != nil {
		t.Fatal("image expiry removed alarm metadata")
	}
	if _, err := db.media(other, true); err == nil {
		t.Fatal("expired image available")
	}
}
