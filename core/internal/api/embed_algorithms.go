package api

import (
	"camera-hub/internal/algorithm"
	"camera-hub/internal/model"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type analysisState struct {
	Enabled bool   `json:"enabled"`
	Status  string `json:"status"`
}

type analysisDevices map[string]map[string]analysisState

func algorithmRevision(cfg model.AlgorithmConfig) string {
	b, _ := json.Marshal(model.NormalizeAlgorithm(cfg))
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func aiStartup() string {
	socket := os.Getenv("CAMERA_HUB_VISION_SOCKET")
	if socket == "" {
		return "disabled"
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(socket), "startup"))
	if err == nil && len(data) < 64 {
		switch stage := strings.TrimSpace(string(data)); stage {
		case "checking", "installing", "retrying", "starting", "ready", "dependency_failed", "permission_failed", "worker_failed", "cry_failed":
			return stage
		}
	}
	return "unknown"
}

func (h *Hub) analysisStates(cfg model.AlgorithmConfig, scope []string, native map[string][]model.EventType, local map[string][]string, vision map[string]bool, cry bool) analysisDevices {
	devices := make(analysisDevices)
	running := h.algorithms.Running()
	stopped := !cfg.Enabled || !h.algorithms.Enabled() || h.safety.Snapshot().SafetyStopped
	for _, d := range h.Devices() {
		if !d.Enabled || !deviceAllowed(scope, d.ID) {
			continue
		}
		selected := cfg.ModelsFor(*d)
		byKind := map[string]analysisState{}
		devices[d.ID] = byKind
		for _, kind := range []string{"local-motion", "local-sound", "local-cry", "local-human", "local-face", "local-baby-cover"} {
			if model.RequiresAudio(kind) && !d.Capabilities.Audio {
				continue
			}
			item := analysisState{Enabled: slices.Contains(selected, kind)}
			switch {
			case !item.Enabled:
				item.Status = "disabled"
			case stopped:
				item.Status = "stopped"
			case strings.Contains(","+cfg.Paused+",", ","+d.ID+","):
				item.Status = "paused"
			case slices.Contains(native[d.ID], model.AlgorithmEvent(kind)):
				item.Status = "native"
			case slices.Contains(running[d.ID], kind):
				item.Status = "running"
			case kind == "local-cry" && !cry, kind != "local-motion" && !model.RequiresAudio(kind) && !vision[kind]:
				item.Status = "unavailable"
			case slices.Contains(local[d.ID], kind):
				item.Status = "scheduled"
			default:
				item.Status = "idle"
			}
			byKind[kind] = item
		}
	}
	return devices
}

func (h *Hub) readAnalysis(ctx context.Context, scope []string) analysisDevices {
	vision, cry := algorithm.VisionAvailable(ctx), algorithm.CryAvailable()
	h.mu.RLock()
	cfg := h.algorithmConfig
	h.mu.RUnlock()
	native, local := h.algorithms.Coverage()
	return h.analysisStates(cfg, scope, native, local, vision, cry)
}

func (s *Server) handleEmbedAlgorithms(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, 405, model.ErrUnsupported)
		return
	}
	id, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureAnalysisControl}, "")
	if !ok {
		return
	}
	scope, _, ok := s.embedTokens.deviceGrants(id)
	if !ok {
		writeError(w, 401, model.ErrDisabled)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"devices": s.hub.readAnalysis(r.Context(), scope)})
}

func (s *Server) embedAlgorithm(w http.ResponseWriter, r *http.Request, id, kind string) {
	if r.Method != http.MethodPut {
		writeError(w, 405, model.ErrUnsupported)
		return
	}
	if _, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureAnalysisControl}, id); !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !model.SupportedAlgorithmModel(kind) || decodeJSON(r, &body) != nil || body.Enabled == nil {
		writeError(w, 400, model.ErrUnsupported)
		return
	}
	if err := s.hub.setDeviceAlgorithm(id, kind, *body.Enabled); err != nil {
		handleError(w, err)
		return
	}
	item, ok := s.hub.readAnalysis(r.Context(), []string{id})[id][kind]
	if !ok {
		handleError(w, model.ErrNotFound)
		return
	}
	writeJSON(w, 200, item)
}

// Only mutate the selected pair. Never enable a global or paused pipeline on
// behalf of a device-scoped client. Startup readiness is reported separately.
func (h *Hub) setDeviceAlgorithm(id, kind string, on bool) error {
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	d, err := h.Device(id)
	if err != nil {
		return err
	}
	if !d.Enabled || !model.SupportedAlgorithmModel(kind) || model.RequiresAudio(kind) && !d.Capabilities.Audio {
		return model.ErrUnsupported
	}
	next := h.settingsSnapshot()
	cfg := &next.Algorithms
	if slices.Contains(cfg.ModelsFor(*d), kind) == on {
		return nil
	}
	if on && h.safety.Snapshot().SafetyStopped {
		return model.ErrDisabled
	}
	targets := map[string][]string{}
	if cfg.Targets == nil {
		for _, dev := range h.Devices() {
			if kinds := cfg.ModelsFor(*dev); len(kinds) > 0 {
				targets[dev.ID] = kinds
			}
		}
	} else {
		for key, kinds := range cfg.Targets {
			targets[key] = slices.Clone(kinds)
		}
	}
	if on {
		targets[id] = append(targets[id], kind)
	} else {
		targets[id] = slices.DeleteFunc(targets[id], func(v string) bool { return v == kind })
		if len(targets[id]) == 0 {
			delete(targets, id)
		}
	}
	cfg.Targets = targets
	if err = h.normalizeTargets(cfg); err != nil {
		return err
	}
	if err = h.settingsStore.save(next); err != nil {
		return fmt.Errorf("无法保存算法配置")
	}
	h.mu.Lock()
	h.algorithmConfig = *cfg
	h.mu.Unlock()
	h.syncAlgorithms()
	return nil
}
