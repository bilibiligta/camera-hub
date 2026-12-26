package api

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
)

func recordDiagnostic(area, level, message string) {
	diagnostics.Record(area, level, message)
}

type diagnosticQuery struct {
	log      *diagnostics.Log
	filter   diagnostics.Filter
	download bool
	limitKiB int
}

// time.Parse alone accepts single-digit hours and normalizes some invalid offsets.
var diagnosticTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])$`)

// Parse the complete query before touching a log. URL.Query silently drops
// malformed values, which could turn a filtered deletion into a full clear.
func parseDiagnosticQuery(r *http.Request) (diagnosticQuery, bool) {
	var q diagnosticQuery
	if len(r.URL.RawQuery) > 512 || r.ContentLength != 0 {
		return q, false
	}
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return q, false
	}
	switch params.Get("category") {
	case "operations":
		q.log = diagnostics.Operations
	case "runtime":
		q.log = diagnostics.Runtime
	case "":
		// Existing clients use a bare GET or DELETE for runtime only.
		if r.Method != http.MethodGet && (r.Method != http.MethodDelete || r.URL.RawQuery != "") {
			return q, false
		}
		q.log = diagnostics.Runtime
	default:
		return q, false
	}
	for name, values := range params {
		if len(values) != 1 || values[0] == "" {
			return q, false
		}
		raw := values[0]
		if r.Method == http.MethodPatch && name != "category" && name != "limit_kib" {
			return q, false
		}
		switch name {
		case "category":
		case "start", "end":
			if !diagnosticTime.MatchString(raw) {
				return q, false
			}
			t, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || t.IsZero() {
				return q, false
			}
			if name == "start" {
				q.filter.Start = t
			} else {
				q.filter.End = t
			}
		case "through":
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n <= 0 {
				return q, false
			}
			q.filter.Through = n
		case "download":
			if r.Method != http.MethodGet || raw != "1" {
				return q, false
			}
			q.download = true
		case "limit_kib":
			n, err := strconv.Atoi(raw)
			if r.Method != http.MethodPatch || err != nil || n < 1 || n > diagnostics.MaxLimitKiB {
				return q, false
			}
			q.limitKiB = n
		default:
			return q, false
		}
	}
	if !q.filter.End.IsZero() && !q.filter.Start.IsZero() && q.filter.End.Before(q.filter.Start) {
		return q, false
	}
	return q, r.Method != http.MethodPatch || q.limitKiB != 0
}

func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodDelete, http.MethodPatch:
	default:
		writeError(w, http.StatusMethodNotAllowed, model.ErrUnsupported)
		return
	}
	q, ok := parseDiagnosticQuery(r)
	if !ok {
		writeError(w, http.StatusBadRequest, model.ErrUnsupported)
		return
	}
	switch r.Method {
	case http.MethodGet:
		page := q.log.Read(q.filter)
		if q.download {
			w.Header().Set("Content-Disposition", `attachment; filename="camera-hub-`+page.Category+`.json"`)
			diagnostics.RecordAction(diagnostics.ActionLogDownload)
		}
		writeJSON(w, http.StatusOK, page)
	case http.MethodDelete:
		removed := q.log.Remove(q.filter)
		// Do not repopulate the operations log when clearing it.
		if removed > 0 && q.log == diagnostics.Runtime {
			diagnostics.RecordAction(diagnostics.ActionLogDelete)
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "cleared", "removed": removed})
	case http.MethodPatch:
		if !q.log.SetLimitKiB(q.limitKiB) {
			writeError(w, http.StatusBadRequest, model.ErrUnsupported)
			return
		}
		diagnostics.RecordAction(diagnostics.ActionLogLimit)
		writeJSON(w, http.StatusOK, map[string]int{"limit_bytes": q.limitKiB * 1024})
	}
}
