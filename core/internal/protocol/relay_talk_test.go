package protocol

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

func TestRelayTalkRoundTrip(t *testing.T) {
	reader := make(chan *http.Response, 1)
	fetch := &http.Client{Timeout: 3 * time.Second}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"producers":[{"medias":["audio, sendonly, PCMU/8000"]}]}`)
			return
		}
		source, err := url.Parse(r.URL.Query().Get("src"))
		if err != nil || source.Hostname() != "127.0.0.1" || source.Scheme != "http" || len(source.Path) < 20 ||
			r.Method != http.MethodPost || r.URL.Path != "/api/streams" || r.URL.Query().Get("dst") != "camera&1" {
			t.Error("wrong play request")
			http.Error(w, "bad request", 400)
			return
		}
		resp, err := fetch.Get(source.Scheme + "://" + source.Host + "/wrong")
		if err != nil || resp.StatusCode != 404 {
			t.Error("incorrect path should not be accepted")
			return
		}
		resp.Body.Close()
		resp, err = fetch.Get(source.String())
		if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "audio/basic" {
			t.Error("unable to open audio stream")
			return
		}
		reader <- resp
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	adapter := NewONVIFAdapter(model.DeviceConfig{ID: "camera&1"}, server.Client(), &Go2RTCClient{HTTP: server.Client(), BaseURL: server.URL})
	defer adapter.Close()
	input := bytes.Repeat([]byte{0xd5, 0x55, 0xaa, 0x2a, 0xff, 0x7f}, 200)
	want := bytes.Repeat([]byte{0xfe, 0x7e, 0x80, 0x00, 0xd1, 0x51}, 200)
	if !errors.Is(adapter.WriteTalkAudio(t.Context(), input), model.ErrDisabled) {
		t.Fatal("accepted audio before start")
	}
	startCtx, cancel := context.WithCancel(t.Context())
	err := adapter.Talk(startCtx, true)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	resp := <-reader
	defer resp.Body.Close()
	duplicate, err := fetch.Get(resp.Request.URL.String())
	if err != nil {
		t.Fatal("duplicate reader request failed")
	}
	duplicate.Body.Close()
	if duplicate.StatusCode != 404 {
		t.Error("extra reader accepted")
	}
	if !errors.Is(adapter.Talk(t.Context(), true), model.ErrConflict) {
		t.Fatal("concurrent start must fail")
	}
	for _, invalid := range [][]byte{nil, make([]byte, 8001)} {
		if err := adapter.WriteTalkAudio(t.Context(), invalid); err == nil {
			t.Error("invalid frame accepted")
		}
	}
	if err := adapter.WriteTalkAudio(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(want))
	if _, err := io.ReadFull(resp.Body, got); err != nil || !bytes.Equal(got, want) {
		t.Fatal("incorrect PCMU audio")
	}
	if err := adapter.Talk(startCtx, false); err != nil {
		t.Fatal("canceled request prevented stop")
	}
	if n, err := resp.Body.Read(got); n != 0 || err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Error("audio channel still open after stop")
	}
	if !errors.Is(adapter.WriteTalkAudio(t.Context(), input), model.ErrDisabled) {
		t.Error("accepted audio after stop")
	}
}

func TestRelayTalkNoConsumerFailsClosed(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "source-must-not-leak", status)
		}))
		relay := NewRelayTalk(&Go2RTCClient{HTTP: server.Client(), BaseURL: server.URL}, "cam")
		if err := relay.Talk(t.Context(), true); !errors.Is(err, model.ErrUnsupported) || strings.Contains(err.Error(), "source-must-not-leak") {
			t.Error("missing consumer not detected")
		}
		if !errors.Is(relay.WriteTalkAudio(t.Context(), []byte{1}), model.ErrDisabled) {
			t.Error("failed session accepted audio")
		}
		server.Close()
	}
	for _, base := range []string{"https://elsewhere.invalid", "http://192.0.2.1", "file://localhost/test"} {
		relay := NewRelayTalk(&Go2RTCClient{HTTP: http.DefaultClient, BaseURL: base}, "cam")
		if !errors.Is(relay.Talk(t.Context(), true), model.ErrUnsupported) {
			t.Error("accepted off-host relay")
		}
	}
}

func TestRelayTalkStopInterruptsNegotiation(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("negotiation did not cancel")
		}
	}))
	defer server.Close()
	relay := NewRelayTalk(&Go2RTCClient{HTTP: server.Client(), BaseURL: server.URL}, "cam")
	result := make(chan error, 1)
	go func() { result <- relay.Talk(t.Context(), true) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("negotiation did not start")
	}
	if !errors.Is(relay.WriteTalkAudio(t.Context(), []byte{1}), model.ErrDisabled) {
		t.Error("accepted audio during negotiation")
	}
	if err := relay.Talk(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("negotiation succeeded after stop")
		}
	case <-time.After(time.Second):
		t.Error("negotiation blocked after stop")
	}
}

func TestRelayTalkIdleTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	session := &relaySession{
		ctx: ctx, cancel: cancel, path: "/test", ready: make(chan struct{}), connected: make(chan struct{}),
		frames: make(chan relayFrame), idle: 20 * time.Millisecond,
	}
	close(session.ready)
	server := httptest.NewServer(session)
	defer server.Close()
	resp, err := server.Client().Get(server.URL + session.path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Error("idle relay did not shut down")
	}
}

func TestSeparateONVIFTalk(t *testing.T) {
	for _, mode := range []string{model.TalkSeparate, model.TalkAuto} {
		t.Run(mode, func(t *testing.T) { separateTalk(t, mode) })
	}
}
func separateTalk(t *testing.T, mode string) {
	created, removed := make(chan string, 1), make(chan string, 1)
	reader := make(chan *http.Response, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if mode == model.TalkAuto && (q.Get("src") == "cam" || q.Get("dst") == "cam") {
			w.WriteHeader(400)
			return
		}
		switch r.Method {
		case "PATCH":
			if !strings.HasPrefix(q.Get("name"), ".camera-hub-talk-") || q.Get("src") != "rtsp://192.0.2.50/main" {
				t.Error("wrong temporary stream")
			}
			created <- q.Get("name")
		case "GET":
			name := <-created
			if q.Get("src") != name {
				t.Error("probed preview")
			}
			created <- name
			io.WriteString(w, `{"producers":[{"medias":["audio, sendonly, PCMA/8000"]}]}`)
		case "POST":
			name := <-created
			if q.Get("dst") != name {
				t.Error("used preview")
			}
			created <- name
			resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(q.Get("src"))
			if err != nil {
				t.Error(err)
				return
			}
			reader <- resp
		case "DELETE":
			removed <- q.Get("src")
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	a := NewONVIFAdapter(model.DeviceConfig{ID: "cam", ONVIFVideo: "rtsp", RTSPURL: "rtsp://192.0.2.50/main"}, server.Client(), &Go2RTCClient{HTTP: server.Client(), BaseURL: server.URL})
	ctx := context.WithValue(t.Context(), model.TalkModeKey{}, mode)
	if err := a.Talk(ctx, true); err != nil {
		t.Fatal(err)
	}
	resp := <-reader
	defer resp.Body.Close()
	voice := bytes.Repeat([]byte{0xd5}, 320)
	if err := a.WriteTalkAudio(ctx, voice); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 364)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || !bytes.Equal(buf[44:], voice) {
		t.Fatal("bad audio")
	}
	if err := a.Talk(ctx, false); err != nil {
		t.Fatal(err)
	}
	select {
	case name := <-removed:
		if name != <-created {
			t.Fatal("deleted wrong stream")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("alias not removed")
	}
}
