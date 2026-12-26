package api

import (
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type warmJob struct {
	cancel context.CancelFunc
	timer  *time.Timer
	done   chan struct{}
}

// Under editMu, keep one raw video consumer per opted-in device. No recording or audio.
func (h *Hub) keepWarm(id string, preview bool) {
	h.mu.RLock()
	cfg := h.configs[id]
	native, direct := h.adapters[id].(protocol.NativeProvider)
	h.mu.RUnlock()
	if !cfg.Enabled || cfg.Protocol == model.ProtocolGB28181 || !(cfg.PreviewMode == "always" || cfg.PreviewMode == "balanced" && preview) {
		return
	}
	h.detectorMu.Lock()
	parent := h.runCtx
	h.detectorMu.Unlock()
	if parent == nil || parent.Err() != nil || (!direct && (h.go2rtc == nil || h.go2rtc.HTTP == nil)) {
		return
	}
	h.warmMu.Lock()
	defer h.warmMu.Unlock()
	if h.warm == nil {
		h.warm = map[string]*warmJob{}
	}
	if old := h.warm[id]; old != nil {
		if old.timer == nil || old.timer.Reset(90*time.Second) {
			return
		}
		old.timer.Stop()
		old.cancel()
	}
	ctx, cancel := context.WithCancel(parent)
	job := &warmJob{cancel: cancel, done: make(chan struct{})}
	h.warm[id] = job
	if cfg.PreviewMode == "balanced" {
		job.timer = time.AfterFunc(90*time.Second, cancel)
	}
	go func() {
		defer close(job.done)
		defer cancel()
		defer func() {
			h.warmMu.Lock()
			if h.warm[id] == job {
				delete(h.warm, id)
			}
			h.warmMu.Unlock()
		}()
		if direct {
			for ctx.Err() == nil {
				_ = native.Warm(ctx, "main")
				select {
				case <-ctx.Done():
					return
				case <-time.After(10 * time.Second):
				}
			}
			return
		}
		client := *h.go2rtc.HTTP
		client.Timeout = 0
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		target := strings.TrimRight(h.go2rtc.BaseURL, "/") + "/api/stream.mp4?video=h264,h265&src=" + url.QueryEscape(id)
		for ctx.Err() == nil {
			req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
			if err != nil {
				return
			}
			resp, err := client.Do(req)
			if err == nil {
				if resp.StatusCode == 200 {
					_, _ = io.Copy(io.Discard, resp.Body)
				}
				resp.Body.Close()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
		}
	}()
}

func (h *Hub) endWarm(id string) {
	h.warmMu.Lock()
	var wait []*warmJob
	for key, j := range h.warm {
		if id == "" || id == key {
			delete(h.warm, key)
			if j.timer != nil {
				j.timer.Stop()
			}
			j.cancel()
			wait = append(wait, j)
		}
	}
	h.warmMu.Unlock()
	for _, j := range wait {
		<-j.done
	}
}
