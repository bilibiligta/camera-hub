package api

import (
	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
	"net/http"
)

func recordDiagnostic(area, level, message string) {
	diagnostics.Record(area, level, message)
}

func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]interface{}{"entries": diagnostics.Recent()})
	case http.MethodDelete:
		if err := requireAdmin(r); err != nil {
			handleError(w, err)
			return
		}
		diagnostics.Clear()
		writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
	default:
		writeError(w, http.StatusMethodNotAllowed, model.ErrUnsupported)
	}
}
