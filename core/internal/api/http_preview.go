package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	mp4 "github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

// Buffer only the initialization segment. FFmpeg can split the moov box
// across writes. Do not send status 200 before codec discovery succeeds.
type previewWriter struct {
	w       http.ResponseWriter
	check   func() bool
	init    []byte
	started bool
	begin   time.Time
	stage   diagnostics.Stage
}

func previewCodecs(data []byte) (string, error) {
	r := bytes.NewReader(data)
	for r.Len() >= 8 {
		box, err := mp4.ReadBoxInfo(r)
		if err != nil || box.Offset+box.Size > uint64(len(data)) {
			return "", nil
		}
		if box.Size < box.HeaderSize || box.Size == 0 {
			return "", media.ErrFormat
		}
		if box.Type != mp4.BoxTypeMoov() {
			if _, err = box.SeekToEnd(r); err != nil {
				return "", media.ErrFormat
			}
			continue
		}
		var init fmp4.Init
		if err := init.Unmarshal(bytes.NewReader(data[:box.Offset+box.Size])); err != nil {
			return "", media.ErrFormat
		}
		video, audio := "", ""
		for _, track := range init.Tracks {
			switch c := track.Codec.(type) {
			case *codecs.H264:
				if len(c.SPS) < 4 {
					return "", media.ErrFormat
				}
				video = fmt.Sprintf("avc1.%X", c.SPS[1:4])
			case *codecs.MPEG4Audio:
				audio = ",mp4a.40.2"
			}
		}
		if video == "" {
			return "", media.ErrFormat
		}
		return video + audio, nil
	}
	return "", nil
}

func (p *previewWriter) Write(data []byte) (int, error) {
	n := len(data)
	if !p.check() {
		return 0, media.ErrClosed
	}
	if !p.started {
		if n+len(p.init) > 256<<10 {
			return 0, media.ErrFormat
		}
		p.init = append(p.init, data...)
		desc, err := previewCodecs(p.init)
		if err != nil {
			return 0, err
		}
		if desc == "" {
			return n, nil
		}
		h := p.w.Header()
		h.Set("X-Camera-Hub-Codecs", desc)
		h.Set("Content-Type", "video/mp4")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Accel-Buffering", "no")
		h.Set("Cache-Control", "private, no-store, no-transform")
		data, p.init = p.init, nil
		p.started = true
		diagnostics.RecordStage(p.stage, p.begin, nil)
		diagnostics.RecordAction(diagnostics.ActionPreview)
	}
	controller := http.NewResponseController(p.w)
	_ = controller.SetWriteDeadline(time.Now().Add(12 * time.Second))
	if _, err := p.w.Write(data); err != nil {
		return 0, err
	}
	if err := controller.Flush(); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *Server) handleHTTPPreview(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		writeError(w, 405, errors.New("仅支持 GET"))
		return
	}
	profile := r.URL.Query().Get("profile")
	if profile == "" {
		profile = "main"
	}
	if profile != "main" && profile != "sub" {
		handleError(w, model.ErrUnsupported)
		return
	}
	a := s.hub.lookup(id)
	if a == nil {
		handleError(w, model.ErrNotFound)
		return
	}
	if !a.Device().Enabled {
		handleError(w, model.ErrDisabled)
		return
	}
	s.httpViewers.Add(1)
	defer s.httpViewers.Add(-1)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s.hub.detectorMu.Lock()
	life := s.hub.runCtx
	s.hub.detectorMu.Unlock()
	if life != nil {
		stop := context.AfterFunc(life, cancel)
		defer stop()
	}
	setup, end := context.WithTimeout(ctx, 18*time.Second)
	defer end()
	begin := time.Now()
	var src string
	var err error
	switch source := a.(type) {
	case interface {
		HTTPPreviewInput(context.Context, string) (string, error)
	}:
		src, err = source.HTTPPreviewInput(setup, profile)
	case *protocol.XiaomiAdapter:
		if profile == "sub" {
			handleError(w, model.ErrUnsupported)
			return
		}
		src, err = source.SourceURL(setup)
	default:
		handleError(w, model.ErrUnsupported)
		return
	}
	stage := diagnostics.HTTPInput
	var encode bool
	if err == nil {
		stage = diagnostics.HTTPProbe
		encode, err = media.HTTPPreviewNeedsTranscode(setup, src)
	}
	if err == nil {
		stage = diagnostics.HTTPRemux
		if encode {
			stage = diagnostics.HTTPTranscode
		}
	}
	end()
	auth := r.Header.Get("Authorization")
	var next time.Time
	out := &previewWriter{w: w, begin: begin, stage: stage, check: func() bool {
		if ctx.Err() != nil {
			return false
		}
		if now := time.Now(); !now.Before(next) {
			if s.hub.lookup(id) != a || !s.auth.sessionActive(auth) {
				return false
			}
			next = now.Add(time.Second)
		}
		return true
	}}
	if err == nil && out.check() {
		if encode && !s.hub.transcode.Enabled {
			err = media.ErrBudget
		} else {
			err = media.WriteHTTPPreview(ctx, src, out, encode, s.hub.transcodeLimiter)
		}
	}
	if !out.started {
		failure := err
		if failure == nil {
			failure = media.ErrClosed
		}
		diagnostics.RecordStage(stage, begin, failure)
	}
	if !out.started && ctx.Err() == nil {
		if errors.Is(err, model.ErrUnsupported) {
			handleError(w, err)
			return
		}
		if errors.Is(err, media.ErrBudget) {
			w.Header().Set("X-Camera-Hub-Error", "transcode_busy")
		}
		writeMediaFailure(w, err, "HTTP 预览未收到可播放的音视频，请检查设备或切换码流")
	}
}
