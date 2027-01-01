package api

import (
	"net/http"

	"camera-hub/internal/model"
)

// Status is a separate read grant. Never forward settings, device identifiers,
// log messages, network details, paths or individual alarm payloads to HA.
func (s *Server) handleEmbedStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeError(w, 405, model.ErrUnsupported)
		return
	}
	token, ok := s.authorizeEmbed(w, r, []string{EmbedFeatureStatus}, "")
	if !ok {
		return
	}
	scope, _, ok := s.embedTokens.deviceGrants(token)
	if !ok {
		writeError(w, 401, model.ErrDisabled)
		return
	}
	h := s.hub
	out := h.embedSystemStatus()
	safety := h.Safety().Snapshot()
	out["safety_stopped"] = safety.SafetyStopped
	out["ptz_enabled"] = safety.PTZEnabled
	out["talk_enabled"] = safety.TalkEnabled
	out["audio_enabled"] = safety.AudioEnabled
	out["record_enabled"] = safety.RecordEnabled
	out["automation_enabled"] = safety.AutomationEnabled
	h.mu.RLock()
	cfg := h.algorithmConfig
	out["record_days"] = h.config.Record.Days
	out["record_quota_gib"] = h.config.Record.MaxGB
	out["transcode_enabled"] = h.config.Transcode.Enabled
	out["transcode_limit"] = h.config.Transcode.MaxConcurrent
	out["transcode_active"] = h.TranscodeUsed()
	h.mu.RUnlock()
	out["gb_enabled"], out["gb_running"] = false, false
	if s.gb28181 != nil {
		gb := s.gb28181.Status()
		out["gb_enabled"], out["gb_running"] = gb.Enabled, gb.Running
	}
	a := h.algorithmView(cfg)
	out["analysis_enabled"] = a["enabled"]
	out["ai_startup"] = a["ai_startup"]
	out["vision_configured"] = a["vision_configured"]
	out["cry_ready"] = a["cry_available"]
	vision := a["vision_available"].(map[string]bool)
	out["human_ready"], out["face_ready"], out["cover_ready"] = vision["local-human"], vision["local-face"], vision["local-baby-cover"]
	states := a["runtime"].(analysisDevices)
	subs := a["subscriptions"].(map[string]string)
	failures := a["subscription_errors"].(map[string]string)
	counts := map[string]int{
		"cameras_enabled": 0, "stream_ready": 0, "media_inputs": 0, "media_readers": 0,
		"gb_cameras": 0, "onvif_cameras": 0, "rtsp_cameras": 0, "xm_cameras": 0, "xiaomi_cameras": 0,
		"recording": 0, "record_starting": 0, "recording_errors": 0, "buffering": 0, "event_pending": 0, "record_audio_warnings": 0,
		"algorithms_selected": 0, "algorithms_running": 0, "algorithms_native": 0, "algorithms_unavailable": 0, "algorithms_scheduled": 0, "algorithms_paused": 0,
		"subscriptions_ok": 0, "subscription_errors": 0, "recent_events": 0,
	}
	inc := func(k string, yes bool) {
		if yes {
			counts[k]++
		}
	}
	protocols := map[model.Protocol]string{model.ProtocolGB28181: "gb_cameras", model.ProtocolONVIF: "onvif_cameras", model.ProtocolRTSP: "rtsp_cameras", model.ProtocolXM: "xm_cameras", model.ProtocolXiaomi: "xiaomi_cameras"}
	for _, d := range h.Devices() {
		if !d.Enabled || !deviceAllowed(scope, d.ID) {
			continue
		}
		counts["cameras_enabled"]++
		if p, ok := protocols[d.Protocol]; ok {
			counts[p]++
		}
		inc("stream_ready", d.StreamReady)
		counts["media_inputs"] += d.MediaInputs
		counts["media_readers"] += d.MediaReaders
		st := h.Recorder().Status(d.ID)
		inc("recording", st.Active)
		inc("record_starting", st.Starting)
		inc("recording_errors", st.Failure != "")
		inc("buffering", st.Buffering)
		inc("event_pending", st.EventPending)
		inc("record_audio_warnings", st.AudioWarning != "")
		inc("subscriptions_ok", subs[d.ID] == "subscribed")
		inc("subscription_errors", failures[d.ID] != "" || subs[d.ID] == "retrying")
		for _, item := range states[d.ID] {
			inc("algorithms_selected", item.Enabled)
			switch item.Status {
			case "running", "native", "unavailable", "scheduled", "paused":
				counts["algorithms_"+item.Status]++
			}
		}
	}
	h.recentMu.RLock()
	for _, e := range h.recentEvents {
		inc("recent_events", e.DeviceID != "" && deviceAllowed(scope, e.DeviceID))
	}
	h.recentMu.RUnlock()
	for k, n := range counts {
		out[k] = n
	}
	writeJSON(w, 200, out)
}
