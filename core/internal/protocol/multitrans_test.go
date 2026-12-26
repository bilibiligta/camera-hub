package protocol

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"camera-hub/internal/model"
)

func TestMultitransLocalOnly(t *testing.T) {
	for _, raw := range []string{"rtsp://example:pass@192.0.2.1/live", "rtsp://example:pass@127.0.0.1/live", "rtsps://example:pass@10.0.0.8/live", "rtsp://example:pass@10.0.0.8:0/", "rtsp://example:pass@10.0.0.8:65536/"} {
		host, user, err := multitransTarget(raw)
		if err == nil || host != "" || user != nil {
			t.Fatal("invalid MULTITRANS endpoint accepted")
		}
	}
	for _, port := range []string{"", ":8554"} {
		host, user, err := multitransTarget("rtsp://example:mock%40pw@10.0.0.8" + port + "/live?ignored=yes#ignored")
		if port == "" {
			port = ":554"
		}
		if err != nil || user == nil || user.String()+"@"+host != "example:mock%40pw@10.0.0.8"+port {
			t.Fatal("did not preserve only endpoint and local login")
		}
	}
}

func TestMultitransChallengeWithoutCredentials(t *testing.T) {
	cfg := model.DeviceConfig{TalkProtocol: model.TalkProtocolMultitrans, RTSPURL: "rtsp://10.0.0.8/live"}
	deny := func(_ context.Context, _, _ string) (net.Conn, error) {
		c, peer := net.Pipe()
		go func() {
			defer peer.Close()
			_ = peer.SetDeadline(time.Now().Add(time.Second))
			if _, err := peer.Read(make([]byte, 4096)); err == nil {
				_, _ = io.WriteString(peer, "RTSP/1.0 401 Unauthorized\r\nCSeq: 1\r\n\r\n")
			}
		}()
		return c, nil
	}
	client := &http.Client{Transport: &http.Transport{DialContext: deny}}
	a := NewRTSPAdapter(cfg, &Go2RTCClient{HTTP: client})
	defer a.Close()
	if !errors.Is(a.Talk(t.Context(), true), model.ErrInvalidCredentials) {
		t.Fatal("missing credentials accepted")
	}
	if !errors.Is(a.WriteTalkAudio(t.Context(), []byte{1}), model.ErrDisabled) {
		t.Fatal("unauthorized session accepted audio")
	}
}

func TestMultitransLifetime(t *testing.T) {
	t.Run("accepted", func(t *testing.T) { exerciseMultitrans(t, true, false) })
	t.Run("denied", func(t *testing.T) { exerciseMultitrans(t, true, true) })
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
		a := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: server.URL, ONVIFProfile: profile, Capabilities: model.Capabilities{PTZ: true}}, loopbackClient(t), nil)
		if got, err := a.profileToken(t.Context(), server.URL); err != nil || got != want {
			t.Errorf("profile %q: got %q, want %q", profile, got, want)
		}
	}
}
