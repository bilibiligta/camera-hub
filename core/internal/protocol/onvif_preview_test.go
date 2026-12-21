package protocol

import (
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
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
	var discovery atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/streams" {
			if r.URL.Query().Get("name") != "sample" || r.URL.Query().Get("src") != "rtsp://127.0.0.1/main" {
				t.Error("unexpected stream registration")
			}
			return
		}
		payload, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(payload), "<trt:GetProfiles/>"):
			discovery.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
		case strings.Contains(string(payload), "<trt:ProfileToken>chosen</trt:ProfileToken>"):
			respondONVIF(w, `<GetStreamUriResponse><MediaUri><Uri>rtsp://127.0.0.1/main</Uri></MediaUri></GetStreamUriResponse>`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	relay := &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client(), MemoryOnly: true}
	a := NewONVIFAdapter(model.DeviceConfig{ID: "sample", ONVIFEndpoint: server.URL, ONVIFLowPreview: true, ONVIFProfile: "chosen"}, server.Client(), relay)
	defer a.Close()
	if _, err := a.RawStreamURL(t.Context()); err != nil || discovery.Load() != 0 {
		t.Fatal("raw registration must not require any profile enumeration")
	}
	if url, err := a.StreamURL(t.Context()); err != nil || url != relay.StreamURL("sample") || a.PreviewStreamName() != "sample" || discovery.Load() != 1 {
		t.Fatal("unsupported profile enumeration should keep the explicit source available")
	}
}

func TestONVIFLowPreviewReclaim(t *testing.T) {
	const old = ".camera-hub-h264-first"
	var deleted atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, src := r.URL.Query().Get("name"), r.URL.Query().Get("src")
		switch {
		case r.Method == http.MethodGet && src == old:
			_, _ = io.WriteString(w, `{"consumers":[]}`)
		case r.Method == http.MethodDelete && src == old:
			deleted.Add(1)
		case r.Method == http.MethodPatch && name == old && src == "ffmpeg:.camera-hub-onvif-low-first#video=h264#audio=opus":
		case r.Method == http.MethodPatch && name == ".camera-hub-h264-second" && src == "ffmpeg:second#video=h264#audio=opus":
		default:
			t.Error("unexpected relay operation")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	relay := &Go2RTCClient{HTTP: server.Client(), BaseURL: server.URL, MemoryOnly: true}
	l := NewTranscodeLimiter(1)
	if name, err := l.preview(t.Context(), relay, "first", true); err != nil || name != old {
		t.Fatal("failed to reserve low preview")
	}
	l.previews[old] = time.Time{}
	if name, err := l.Preview(t.Context(), relay, "second"); err != nil || name != ".camera-hub-h264-second" || deleted.Load() != 1 {
		t.Fatal("idle low preview was not reclaimed")
	}
	a := NewONVIFAdapter(model.DeviceConfig{ID: "first"}, server.Client(), relay)
	a.limiter = l
	if err := a.Close(); err != nil || l.Used() != 1 || deleted.Load() != 1 {
		t.Error("closing a reclaimed device affected the next viewer")
	}
}
