package api

import (
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWarmStreamLifetime(t *testing.T) {
	opened := make(chan string, 2)
	ended := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opened <- r.URL.Query().Get("src")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		ended <- struct{}{}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h := &Hub{runCtx: ctx, configs: map[string]model.DeviceConfig{"demo": {Enabled: true, Protocol: model.ProtocolRTSP, PreviewMode: "balanced"}}, go2rtc: &protocol.Go2RTCClient{HTTP: srv.Client(), BaseURL: srv.URL}}
	h.keepWarm("demo", false)
	if len(h.warm) != 0 {
		t.Fatal("balanced started without preview")
	}
	h.keepWarm("demo", true)
	h.keepWarm("demo", true)
	select {
	case name := <-opened:
		if name != "demo" {
			t.Fatal("wrong source")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no preload")
	}
	h.endWarm("demo")
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Fatal("consumer leaked")
	}
	if len(opened) != 0 || len(h.warm) != 0 {
		t.Fatal("duplicate consumer")
	}
}
