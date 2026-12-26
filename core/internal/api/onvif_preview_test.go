package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// 模拟两个分辨率和统一设备端点，验证预览不会覆盖录像、检测与控制共用的原始主流。
func TestONVIFLowPreviewLifecycle(t *testing.T) {
	const id = "sample"
	const collection = "/api/v1/devices"
	const item = collection + "/" + id
	high, _ := apiCamera(t)
	low, _ := apiCamera(t)
	highURI, lowURI := high.LocalURL(), low.LocalURL()
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var response string
		switch {
		case strings.Contains(string(b), "<tds:GetCapabilities>"):
			response = "<GetCapabilitiesResponse/>"
		case strings.Contains(string(b), "<trt:GetProfiles/>"):
			response = `<GetProfilesResponse>
			<Profiles token="tiny"><VideoEncoderConfiguration><Resolution><Width>640</Width><Height>360</Height></Resolution></VideoEncoderConfiguration><PTZConfiguration/></Profiles>
			<Profiles token="full"><VideoEncoderConfiguration><Resolution><Width>2304</Width><Height>1296</Height></Resolution></VideoEncoderConfiguration></Profiles>
			</GetProfilesResponse>`
		case strings.Contains(string(b), "<trt:ProfileToken>tiny</trt:ProfileToken>"):
			response = "<GetStreamUriResponse><MediaUri><Uri>" + lowURI + "</Uri></MediaUri></GetStreamUriResponse>"
		case strings.Contains(string(b), "<trt:ProfileToken>full</trt:ProfileToken>"):
			response = "<GetStreamUriResponse><MediaUri><Uri>" + highURI + "</Uri></MediaUri></GetStreamUriResponse>"
		case strings.Contains(string(b), "<tptz:ProfileToken>tiny</tptz:ProfileToken>"):
			response = "<StopResponse/>"
		default:
			t.Error("unexpected camera operation")
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "<Envelope><Body>"+response+"</Body></Envelope>")
	}))
	defer camera.Close()
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	hits := rejectRelay(t, s.hub)
	s.hub.transcodeLimiter = protocol.NewTranscodeLimiter(1)
	header := adminHeader(t, auth)
	ctx := t.Context()
	request := func(method, path, body string, want int) string {
		t.Helper()
		rec := doRequest(t, s, method, path, header, body)
		if rec.Code != want || strings.Contains(rec.Body.String(), "rtsp://") || strings.Contains(rec.Body.String(), camera.URL) {
			t.Fatalf("%s %s status=%d or unexpected private data", method, path, rec.Code)
		}
		return rec.Body.String()
	}
	base := `{"id":"sample","protocol":"onvif","enabled":true,"capabilities":{"ptz":true,"record":true}`
	request(http.MethodPost, collection, base+`,"onvif_endpoint":"`+camera.URL+`","onvif_low_preview":true}`, 201)
	if high.Readers()+low.Readers() != 0 {
		t.Fatal("adding ONVIF camera started streaming")
	}
	var info struct{ URL string }
	if err := json.Unmarshal([]byte(request(http.MethodGet, item+"/stream?profile=main", "", 200)), &info); err != nil || info.URL != item+"/webrtc?profile=main" {
		t.Fatal("exposed ONVIF source instead of application signaling URL")
	}
	request(http.MethodPost, item+"/webrtc?profile=main", apiOffer(t), 200)
	if high.Readers() != 0 || low.Readers() != 1 {
		t.Fatal("low preview opened the full-resolution source")
	}
	a := s.hub.lookup(id).(*protocol.ONVIFAdapter)
	if src, err := a.SourceURL(ctx); err != nil || src != highURI {
		t.Fatal("recording lost main input")
	}
	if _, err := a.MediaInput(ctx, "main"); err != nil || high.Readers() != 1 || low.Readers() != 1 {
		t.Fatal("analysis did not retain the high-resolution input")
	}
	if err := a.PTZ(ctx, model.PTZCommand{Direction: model.PTZStop}); err != nil {
		t.Fatal("PTZ lost its associated profile")
	}
	request(http.MethodPut, item, base+`,"transcode_h264":true}`, 200)
	if !s.hub.lookup(id).Device().ONVIFLowPreview {
		t.Fatal("edit lost low-preview preference")
	}
	if !s.hub.transcodeLimiter.TryAcquire() {
		t.Fatal("device edit started an encoder")
	}
	request(http.MethodPost, item+"/webrtc?profile=main", apiOffer(t), 200)
	s.hub.transcodeLimiter.Release()
	request(http.MethodDelete, item, "", 200)
	wait, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	for high.Readers()+low.Readers() > 0 {
		select {
		case <-time.After(time.Millisecond * 10):
		case <-wait.Done():
			t.Fatal("camera streams survived device removal")
		}
	}
	if s.hub.TranscodeUsed() != 0 || hits.Load() != 0 {
		t.Fatal("unexpected relay request or leaked encoder")
	}
}

func TestONVIFLowPreviewPersistence(t *testing.T) {
	s, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)
	const collection = "/api/v1/devices"
	const item = collection + "/sample"
	const base = `{"id":"sample","protocol":"onvif","enabled":false`
	request := func(method, path, body string, want int) string {
		t.Helper()
		rec := doRequest(t, s, method, path, header, body)
		if rec.Code != want || strings.Contains(rec.Body.String(), "private-profile") {
			t.Fatalf("status=%d or profile exposed", rec.Code)
		}
		return rec.Body.String()
	}
	check := func(want bool) {
		t.Helper()
		var view model.Device
		data := request(http.MethodGet, item, "", 200)
		if err := json.Unmarshal([]byte(data), &view); err != nil || view.ONVIFLowPreview != want {
			t.Fatal("incorrect preview preference in device response")
		}
		cfg, err := s.hub.deviceStore.load()
		if err != nil || len(cfg) != 1 || cfg[0].ONVIFProfile != "private-profile" || cfg[0].ONVIFLowPreview != want {
			t.Fatal("incorrect stored ONVIF profile or preview preference")
		}
	}
	request(http.MethodPost, collection, `{"id":"sample","protocol":"rtsp","onvif_low_preview":true}`, 400)
	request(http.MethodPost, collection, base+`,"onvif_profile":"private-profile"}`, 201)
	check(false)
	request(http.MethodPut, item, base+`,"onvif_low_preview":true}`, 200)
	request(http.MethodPut, item, base+`,"name":"renamed"}`, 200)
	check(true)
	cfg := s.hub.config
	_ = s.hub.Close()
	hub, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	s = NewServer(hub, auth, "")
	check(true)
	for _, invalid := range []string{`"false"`, "null", "1", "[]", "{}"} {
		request(http.MethodPut, item, base+`,"onvif_low_preview":`+invalid+"}", 400)
		check(true)
	}
	request(http.MethodPut, item, base+`,"onvif_low_preview":false}`, 200)
	check(false)
}
