package api

import (
	"camera-hub/internal/diagnostics"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

func (s *Server) handleSpeakerVolume(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	var body struct {
		Level *int32 `json:"level"`
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || body.Level == nil || dec.Decode(new(any)) != io.EOF {
			writeError(w, http.StatusBadRequest, errors.New("请指定整数喇叭音量"))
			return
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET 和 PUT"))
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/broadcast/speaker/")
	if !validDeviceID.MatchString(id) {
		handleError(w, model.ErrNotFound)
		return
	}
	adapter := s.hub.lookup(id)
	if adapter == nil {
		handleError(w, model.ErrNotFound)
		return
	}
	camera, ok := adapter.(*protocol.ONVIFAdapter)
	if !ok {
		handleError(w, model.ErrUnsupported)
		return
	}
	canWrite := func() bool {
		return s.hub.Safety().TalkEnabled() && s.hub.lookup(id) == camera
	}
	if !canWrite() {
		handleError(w, model.ErrDisabled)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	stage := diagnostics.SpeakerRead
	if body.Level != nil {
		stage = diagnostics.SpeakerWrite
	}
	start := time.Now()
	volume, err := camera.SpeakerVolume(ctx, body.Level, canWrite)
	diagnostics.RecordStage(stage, start, err)
	switch {
	case err == nil:
		if body.Level != nil {
			diagnostics.RecordAction(diagnostics.ActionSpeakerVolume)
		}
		writeJSON(w, http.StatusOK, volume)
	case errors.Is(err, protocol.ErrSpeakerRange):
		writeError(w, http.StatusBadRequest, err)
	case errors.Is(err, model.ErrUnsupported), errors.Is(err, model.ErrConflict), errors.Is(err, model.ErrDisabled):
		handleError(w, err)
	default:
		writeError(w, http.StatusBadGateway, errors.New("未能确认设备喇叭音量，请重新读取"))
	}
}
