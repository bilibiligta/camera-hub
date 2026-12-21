package api

import (
	"camera-hub/internal/model"
	"camera-hub/internal/record"
	"net/http"
	"strings"
)

// Control requires explicit grants. Existing read-only tokens stay read-only.
func (s *Server) embedControl(w http.ResponseWriter, r *http.Request, id, feature string) {
	token, ok := s.authorizeEmbed(w, r, []string{feature}, id)
	if !ok {
		return
	}
	if r.Method != "GET" && r.Method != "PUT" {
		writeError(w, 405, model.ErrUnsupported)
		return
	}
	h := s.hub
	d, err := h.Device(id)
	if err != nil {
		handleError(w, err)
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if r.Method == "PUT" && (decodeJSON(r, &body) != nil || body.Enabled == nil) {
		writeError(w, 400, model.ErrUnsupported)
		return
	}
	ctx := embedSessionContext(r, token)
	if feature == EmbedFeatureRecordControl {
		rec := h.Recorder()
		if !d.Capabilities.Record {
			handleError(w, model.ErrUnsupported)
			return
		}
		if body.Enabled != nil {
			if *body.Enabled {
				err = rec.Start(ctx, id, record.RecordOptions{})
			} else {
				err = rec.Stop(ctx, id)
			}
			if err != nil {
				handleError(w, err)
				return
			}
		}
		st := rec.Status(id)
		writeJSON(w, 200, map[string]bool{"enabled": st.Active || st.Starting})
		return
	}
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	next := h.settingsSnapshot()
	cfg := &next.Algorithms
	contains := func(csv string) bool { return strings.Contains(","+csv+",", ","+id+",") }
	if !cfg.Enabled || !d.Enabled || !h.algorithms.Enabled() || !h.safety.AutomationEnabled() || (cfg.Devices != "" && !contains(cfg.Devices)) || (cfg.Model != "local-motion" && !d.Capabilities.Audio) {
		handleError(w, model.ErrDisabled)
		return
	}
	if body.Enabled != nil && *body.Enabled == contains(cfg.Paused) {
		var paused []string
		for _, v := range strings.Split(cfg.Paused, ",") {
			if v != "" && v != id {
				paused = append(paused, v)
			}
		}
		if !*body.Enabled {
			paused = append(paused, id)
		}
		cfg.Paused = strings.Join(paused, ",")
		if err = h.settingsStore.save(next); err != nil {
			writeError(w, 500, model.ErrUnsupported)
			return
		}
		h.mu.Lock()
		h.algorithmConfig = *cfg
		h.mu.Unlock()
		h.syncAlgorithms()
	}
	writeJSON(w, 200, map[string]bool{"enabled": !contains(cfg.Paused)})
}
