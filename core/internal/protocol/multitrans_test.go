package protocol

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

func TestMultitransLocalOnly(t *testing.T) {
	for _, raw := range []string{"rtsp://example:pass@192.0.2.1/live", "rtsp://example:pass@127.0.0.1/live", "rtsp://10.0.0.8/live", "rtsps://example:pass@10.0.0.8/live", "rtsp://example:pass@10.0.0.8:0/", "rtsp://example:pass@10.0.0.8:65536/"} {
		if src, err := multitransURL(t.Context(), raw); err == nil || src != "" {
			t.Fatal("accepted non-local or invalid source")
		}
	}
	for _, port := range []string{"", ":8554"} {
		src, err := multitransURL(t.Context(), "rtsp://example:mock%40pw@10.0.0.8"+port+"/live?ignored=yes#ignored")
		if port == "" {
			port = ":554"
		}
		if err != nil || src != "multitrans://example:mock%40pw@10.0.0.8"+port {
			t.Fatal("did not preserve only endpoint and local login")
		}
	}
}

func TestMultitransLifetime(t *testing.T) {
	for _, denied := range []bool{false, true} {
		created, deleted := make(chan string, 1), make(chan string, 1)
		reader := make(chan *http.Response, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			switch r.Method {
			case "PATCH":
				if !strings.HasPrefix(q.Get("name"), ".camera-hub-talk-") || !strings.HasPrefix(q.Get("src"), "multitrans://") {
					t.Error("wrong alias")
				}
				created <- q.Get("name")
			case "DELETE":
				deleted <- q.Get("src")
			case "POST":
				alias := <-created
				if q.Get("dst") != alias {
					t.Error("start used wrong stream")
				}
				created <- alias
				if denied {
					http.Error(w, "invalid", 400)
					return
				}
				src, err := url.Parse(q.Get("src"))
				if err != nil || src.Hostname() != "127.0.0.1" {
					t.Error("not local")
					return
				}
				resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(src.String())
				if err != nil {
					t.Error("cannot read channel")
					return
				}
				reader <- resp
			default:
				t.Error("unexpected relay request")
				w.WriteHeader(400)
			}
		}))
		client := &Go2RTCClient{HTTP: srv.Client(), BaseURL: srv.URL}
		a := NewRTSPAdapter(model.DeviceConfig{ID: "cam", TalkProtocol: model.TalkProtocolMultitrans, RTSPURL: "rtsp://10.0.0.8/live", Username: "example", Password: "mock"}, client)
		if err := a.Talk(t.Context(), true); (err != nil) != denied {
			t.Fatal("wrong negotiation result")
		}
		alias := <-created
		if !denied {
			resp := <-reader
			if err := a.WriteTalkAudio(t.Context(), bytes.Repeat([]byte{0xd5}, 320)); err != nil {
				t.Fatal("audio upload failed")
			}
			b := make([]byte, 44+320)
			if _, err := io.ReadFull(resp.Body, b); err != nil || !bytes.Equal(b[:44], alawWAVHeader()) || !bytes.Equal(b[44:], bytes.Repeat([]byte{0xd5}, 320)) {
				t.Fatal("expected PCMA without conversion")
			}
			_ = a.Talk(context.Background(), false)
			resp.Body.Close()
		}
		select {
		case id := <-deleted:
			if id != alias {
				t.Fatal("deleted wrong alias")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("temporary alias leaked")
		}
		_ = a.Close()
		srv.Close()
	}
}

func TestONVIFLowProfile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respondONVIF(w, `<GetProfilesResponse>
        <Profiles token="main"><VideoEncoderConfiguration><Resolution><Width>2304</Width><Height>1296</Height></Resolution></VideoEncoderConfiguration><PTZConfiguration/></Profiles>
        <Profiles token="invalid"><VideoEncoderConfiguration><Resolution><Width>0</Width><Height>1</Height></Resolution></VideoEncoderConfiguration></Profiles>
        <Profiles token="small"><VideoEncoderConfiguration><Resolution><Width>640</Width><Height>360</Height></Resolution></VideoEncoderConfiguration></Profiles>
        <Profiles token="middle"><VideoEncoderConfiguration><Resolution><Width>1280</Width><Height>720</Height></Resolution></VideoEncoderConfiguration><PTZConfiguration/></Profiles>
        </GetProfilesResponse>`)
	}))
	defer server.Close()
	for profile, want := range map[string]string{"@low": "small", "": "main", "explicit": "explicit"} {
		a := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: server.URL, ONVIFProfile: profile, Capabilities: model.Capabilities{PTZ: true}}, server.Client(), nil)
		if got, err := a.profileToken(t.Context(), server.URL); err != nil || got != want {
			t.Errorf("profile %q: got %q, want %q", profile, got, want)
		}
	}
}
