package api

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// 模拟两个分辨率和统一设备端点，验证预览不会覆盖录像、检测与控制共用的原始主流。
func TestONVIFLowPreviewLifecycle(t *testing.T) {
	const (
		id         = "sample"
		low        = ".camera-hub-onvif-low-" + id
		transcoded = ".camera-hub-h264-" + id
		collection = "/api/v1/devices"
		item       = collection + "/" + id
		highURI    = "rtsp://127.0.0.1/higher"
		lowURI     = "rtsp://127.0.0.1/lower"
	)
	var mu sync.Mutex
	streams := map[string]string{}
	var signaled string
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		q := r.URL.Query()
		name, src := q.Get("name"), q.Get("src")
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/api/streams":
			if name == transcoded && streams[low] != lowURI {
				t.Error("transcode requested before the lower resolution input")
			}
			streams[name] = src
		case r.Method == http.MethodDelete && r.URL.Path == "/api/streams":
			delete(streams, src)
		case r.Method == http.MethodPost && r.URL.Path == "/api/webrtc" && streams[src] != "":
			signaled = src
			_, _ = io.WriteString(w, "v=0\r\n")
		default:
			t.Error("unexpected media request")
			http.NotFound(w, r)
		}
	}))
	defer relay.Close()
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
	s.hub.go2rtc = &protocol.Go2RTCClient{HTTP: relay.Client(), BaseURL: relay.URL, MemoryOnly: true}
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
	check := func(want map[string]string, slots int, signal string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !maps.Equal(streams, want) || s.hub.TranscodeUsed() != slots || signaled != signal {
			t.Fatalf("relay mismatch after %q: streams=%d slots=%d signal=%q", signal, len(streams), s.hub.TranscodeUsed(), signaled)
		}
	}
	base := `{"id":"sample","protocol":"onvif","enabled":true,"capabilities":{"ptz":true,"record":true}`
	request(http.MethodPost, collection, base+`,"onvif_endpoint":"`+camera.URL+`","onvif_low_preview":true}`, 201)
	raw := map[string]string{id: highURI}
	preview := map[string]string{id: highURI, low: lowURI}
	converted := map[string]string{id: highURI, low: lowURI, transcoded: "ffmpeg:" + low + "#video=h264#audio=opus"}
	check(raw, 0, "")
	var info struct{ URL string }
	if err := json.Unmarshal([]byte(request(http.MethodGet, item+"/stream?profile=main", "", 200)), &info); err != nil || info.URL != s.hub.go2rtc.StreamURL(low) {
		t.Fatal("GET /stream returned the pre-registered raw input")
	}
	check(preview, 0, "")
	a := s.hub.lookup(id).(*protocol.ONVIFAdapter)
	if src, err := a.SourceURL(ctx); err != nil || src != highURI {
		t.Fatal("recording lost the main input")
	}
	if src, err := a.RawStreamURL(ctx); err != nil || src != s.hub.go2rtc.StreamURL(id) || a.PreviewStreamName() != low {
		t.Fatal("analysis changed the preview")
	}
	if err := a.PTZ(ctx, model.PTZCommand{Direction: model.PTZStop}); err != nil {
		t.Fatal("PTZ did not retain its associated profile")
	}
	check(preview, 0, "")
	// 旧版管理客户端未传新字段，开启转码后仍需保留低清选项，并释放上一次的别名。
	request(http.MethodPut, item, base+`,"transcode_h264":true}`, 200)
	check(raw, 0, "")
	if !s.hub.transcodeLimiter.TryAcquire() {
		t.Fatal("startup reserved a preview slot")
	}
	signal := func() {
		t.Helper()
		request(http.MethodPost, item+"/webrtc?profile=main", "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=recvonly\r\n", 200)
	}
	signal()
	check(preview, 1, low)
	s.hub.transcodeLimiter.Release()
	for range 2 {
		mu.Lock()
		clear(streams)
		signaled = ""
		mu.Unlock()
		signal()
		check(converted, 1, transcoded)
	}
	request(http.MethodDelete, item, "", 200)
	check(nil, 0, transcoded)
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
