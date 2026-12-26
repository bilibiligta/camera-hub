package protocol

import (
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/model"
)

func TestONVIFPreviewProfileSelection(t *testing.T) {
	var r onvifResponse
	if err := xml.Unmarshal([]byte(`<GetProfilesResponse>
		<Profiles token="ptz"><VideoSourceConfiguration><SourceToken>front</SourceToken></VideoSourceConfiguration><VideoEncoderConfiguration><Resolution><Width>1280</Width><Height>720</Height></Resolution></VideoEncoderConfiguration><PTZConfiguration/></Profiles>
		<Profiles token="invalid"><VideoSourceConfiguration><SourceToken>front</SourceToken></VideoSourceConfiguration><VideoEncoderConfiguration><Resolution><Width>100000</Width><Height>7</Height></Resolution></VideoEncoderConfiguration></Profiles>
		<Profiles token="lo"><VideoSourceConfiguration><SourceToken>front</SourceToken></VideoSourceConfiguration><VideoEncoderConfiguration><Resolution><Width>640</Width><Height>360</Height></Resolution></VideoEncoderConfiguration></Profiles>
		<Profiles token="hi"><VideoSourceConfiguration><SourceToken>front</SourceToken></VideoSourceConfiguration><VideoEncoderConfiguration><Resolution><Width>2560</Width><Height>1440</Height></Resolution></VideoEncoderConfiguration></Profiles>
		<Profiles token="other"><VideoSourceConfiguration><SourceToken>back</SourceToken></VideoSourceConfiguration><VideoEncoderConfiguration><Resolution><Width>320</Width><Height>180</Height></Resolution></VideoEncoderConfiguration></Profiles>
		<Profiles token="other-hi"><VideoSourceConfiguration><SourceToken>back</SourceToken></VideoSourceConfiguration><VideoEncoderConfiguration><Resolution><Width>3840</Width><Height>2160</Height></Resolution></VideoEncoderConfiguration></Profiles>
	</GetProfilesResponse>`), &r); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		configured string
		separate   bool
		want       onvifSelection
	}{
		{"", false, singleONVIFProfile("ptz")},
		{"", true, onvifSelection{"hi", "lo", "ptz"}},
		{"ptz", true, onvifSelection{"ptz", "lo", "ptz"}},
		{"lo", true, singleONVIFProfile("lo")},
		{"other-hi", true, onvifSelection{"other-hi", "other", "other-hi"}},
		{"missing", true, singleONVIFProfile("missing")},
		{"@low", true, singleONVIFProfile("other")},
		{"@low", false, singleONVIFProfile("other")},
	} {
		if got := selectONVIFProfiles(r.Profiles, tc.configured, true, tc.separate); got != tc.want {
			t.Errorf("profile=%q separate=%v got %+v want %+v", tc.configured, tc.separate, got, tc.want)
		}
	}
	if got := selectONVIFProfiles(r.Profiles[:1], "", true, true); got != singleONVIFProfile("ptz") {
		t.Error("a single profile should reuse the raw stream")
	}
}

func TestONVIFExplicitProfileIndependentOfPreviewDiscovery(t *testing.T) {
	feed := nativeTestCamera(t)
	var discovery, sources atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Error("relay registration attempted")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		payload, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(payload), "<trt:GetProfiles/>"):
			discovery.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
		case strings.Contains(string(payload), "<trt:ProfileToken>chosen</trt:ProfileToken>"):
			sources.Add(1)
			respondONVIF(w, "<GetStreamUriResponse><MediaUri><Uri>"+xmlEscape(feed.LocalURL())+"</Uri></MediaUri></GetStreamUriResponse>")
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	relay := &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client(), MemoryOnly: true}
	a := NewONVIFAdapter(model.DeviceConfig{ID: "sample", ONVIFEndpoint: server.URL, ONVIFLowPreview: true, ONVIFProfile: "chosen"}, loopbackClient(t), relay)
	defer a.Close()
	if _, err := a.RawStreamURL(t.Context()); err != nil || discovery.Load() != 0 {
		t.Fatal("raw route should not discover preview profiles")
	}
	main, err := a.MediaInput(t.Context(), "main")
	if err != nil || main == "" || discovery.Load() != 0 || sources.Load() != 1 {
		t.Fatal("recording must open the explicit profile without preview discovery")
	}
	route, err := a.StreamURL(t.Context())
	if err != nil || route != "/api/v1/devices/sample/webrtc?profile=main" || a.PreviewStreamName() != "sample" || discovery.Load() != 0 {
		t.Fatal("preview route should be local and lazy")
	}
	answer, err := a.AnswerPreview(t.Context(), "main", nativeVideoOffer(t))
	if err != nil || len(answer) == 0 || discovery.Load() != 1 || sources.Load() != 1 || feed.Readers() != 1 {
		t.Fatal("unsupported low profile must reuse the active main input")
	}
}

func TestNativeClosePreservesRelayPreview(t *testing.T) {
	const old = ".camera-hub-h264-first"
	var deleted atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, src := r.URL.Query().Get("name"), r.URL.Query().Get("src")
		switch {
		case r.Method == http.MethodGet && src == old:
			_, _ = io.WriteString(w, `{"consumers":[]}`)
		case r.Method == http.MethodDelete && src == old:
			deleted.Add(1)
		case r.Method == http.MethodPatch && name == old && src == "ffmpeg:first#video=h264#audio=opus":
		case r.Method == http.MethodPatch && name == ".camera-hub-h264-second" && src == "ffmpeg:second#video=h264#audio=opus":
		default:
			t.Error("unexpected relay operation")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	relay := &Go2RTCClient{HTTP: server.Client(), BaseURL: server.URL, MemoryOnly: true}
	l := NewTranscodeLimiter(1)
	if name, err := l.Preview(t.Context(), relay, "first"); err != nil || name != old {
		t.Fatal("failed to reserve low preview")
	}
	l.previews[old] = time.Time{}
	if name, err := l.Preview(t.Context(), relay, "second"); err != nil || name != ".camera-hub-h264-second" || deleted.Load() != 1 {
		t.Fatal("idle low preview was not reclaimed")
	}
	a := newONVIFAdapter(model.DeviceConfig{ID: "first"}, nativeOptions{client: loopbackClient(t), limiter: l})
	if err := a.Close(); err != nil || l.Used() != 1 || deleted.Load() != 1 {
		t.Error("closing a reclaimed device affected the next viewer")
	}
}

func TestONVIFLowPreviewReclaim(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg required for conversion")
	}
	hi, lo := nativeTestCamera(t), nativeTestCamera(t)
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		switch {
		case strings.Contains(body, "GetProfiles"):
			respondONVIF(w, "<GetProfilesResponse>"+
				"<Profiles token=\"main\"><VideoEncoderConfiguration><Resolution><Width>1280</Width><Height>720</Height></Resolution></VideoEncoderConfiguration></Profiles>"+
				"<Profiles token=\"low\"><VideoEncoderConfiguration><Resolution><Width>320</Width><Height>240</Height></Resolution></VideoEncoderConfiguration></Profiles></GetProfilesResponse>")
		case strings.Contains(body, "GetStreamUri"):
			feed := hi
			if strings.Contains(body, ">low<") {
				feed = lo
			}
			respondONVIF(w, "<GetStreamUriResponse><MediaUri><Uri>"+xmlEscape(feed.LocalURL())+"</Uri></MediaUri></GetStreamUriResponse>")
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer camera.Close()
	limit := NewTranscodeLimiter(2)
	if !limit.TryAcquire() {
		t.Fatal("reserve other preview")
	}
	defer limit.Release()
	cfg := model.DeviceConfig{ID: "sample", Protocol: model.ProtocolONVIF, ONVIFEndpoint: camera.URL, ONVIFLowPreview: true, TranscodeH264: true}
	a, err := NewAdapter(cfg, loopbackClient(t), nil, model.TranscodeConfig{Enabled: true}, limit)
	if err != nil {
		t.Fatal("construct adapter")
	}
	defer a.(Closer).Close()
	if _, err := a.(NativeProvider).MediaInput(t.Context(), "main"); err != nil || hi.Readers() != 1 || lo.Readers() != 0 || limit.Used() != 1 {
		t.Fatal("recording should use only the original high profile")
	}
	offer := nativeVideoOffer(t)
	for range 2 {
		if _, err := a.(PreviewSignaler).AnswerPreview(t.Context(), "main", offer); err != nil || lo.Readers() != 1 || hi.Readers() != 1 || limit.Used() != 2 {
			t.Fatal("low preview should share one original input and one conversion")
		}
	}
	for range 2 {
		if err := a.(Closer).Close(); err != nil || limit.Used() != 1 {
			t.Fatal("closing low preview released the wrong quota")
		}
	}
}
