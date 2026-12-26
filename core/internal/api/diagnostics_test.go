package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/diagnostics"
	"camera-hub/internal/model"
)

func diagnosticsRequest(t *testing.T, role model.Role, method, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/diagnostics"+query, nil)
	if role != "" {
		req = req.WithContext(control.WithHumanSession(req.Context(), "synthetic", role))
	}
	response := httptest.NewRecorder()
	new(Server).handleDiagnostics(response, req)
	return response
}

func TestDiagnosticsRequiresAdminForEveryOperation(t *testing.T) {
	diagnostics.Clear()
	defer diagnostics.Clear()
	diagnostics.Record("talk", "error", "失败")
	for _, role := range []model.Role{"", model.RoleView, model.RoleEvent} {
		for _, req := range []struct{ method, query string }{
			{"GET", ""}, {"GET", "?category=operations&download=1"},
			{"DELETE", "?category=runtime"}, {"PATCH", "?category=runtime&limit_kib=1"},
		} {
			res := diagnosticsRequest(t, role, req.method, req.query)
			if res.Code != http.StatusUnauthorized && res.Code != http.StatusForbidden {
				t.Errorf("%s allowed or processed a request without an admin session, status %d", req.method, res.Code)
			}
		}
	}
	if len(diagnostics.Recent()) != 1 {
		t.Fatal("unauthorized mutation")
	}
}

func TestDiagnosticsInvalidFiltersCannotWidenDeletion(t *testing.T) {
	for _, query := range []string{
		"?category=other", "?category=runtime&start=bad", "?category=runtime&end=",
		"?category=runtime&start=2026-01-02T00:00:00Z&end=2026-01-01T00:00:00Z",
		"?category=runtime&start=0001-01-01T00:00:00Z",
		"?category=runtime&category=operations", "?category=runtime&start=%zz",
		"?category=runtime&through=0", "?category=runtime&through=bad", "?category=runtime&from=bad",
		"?category=runtime&start=2026-01-01T00:00:00Z&start=",
	} {
		diagnostics.Clear()
		diagnostics.Record("events", "error", "历史事件文件关闭失败")
		for _, method := range []string{"GET", "DELETE"} {
			res := diagnosticsRequest(t, model.RoleAdmin, method, query)
			if res.Code != http.StatusBadRequest || len(diagnostics.Recent()) != 1 {
				t.Fatalf("%s accepted invalid criteria or mutated the log, status %d", method, res.Code)
			}
		}
	}
	diagnostics.Clear()
}

func TestDiagnosticsRangeDownloadDeleteAndLimits(t *testing.T) {
	diagnostics.Clear()
	diagnostics.Operations.Remove(diagnostics.Filter{})
	t.Cleanup(func() {
		diagnostics.Runtime.SetLimitKiB(32)
		diagnostics.Clear()
		diagnostics.Operations.Remove(diagnostics.Filter{})
	})
	diagnostics.Record("talk", "error", "设备 synthetic-marker 建立对讲失败: synthetic-marker")
	diagnostics.RecordAction(diagnostics.ActionPreview)
	admin := func(method, query string) *httptest.ResponseRecorder {
		t.Helper()
		res := diagnosticsRequest(t, model.RoleAdmin, method, query)
		if res.Code != 200 || res.Header().Get("Cache-Control") != "no-store" || strings.Contains(res.Body.String(), "synthetic-marker") {
			t.Fatalf("unexpected status, caching or private data in %s response, status %d", method, res.Code)
		}
		return res
	}
	read := func(query string) diagnostics.Snapshot {
		t.Helper()
		var result diagnostics.Snapshot
		if json.Unmarshal(admin("GET", query).Body.Bytes(), &result) != nil || result.Entries == nil {
			t.Fatal("invalid response")
		}
		return result
	}
	initial := read("")
	if initial.Category != "runtime" || len(initial.Entries) != 1 || initial.Entries[0].Area != "talk" {
		t.Fatal("legacy GET must default to runtime")
	}
	ops := read("?category=operations")
	if ops.Total != 1 || ops.Entries[0].Action == "" || ops.Category != "operations" {
		t.Fatal("wrong operation log")
	}
	stamp, err := time.Parse(time.RFC3339, initial.Entries[0].Time)
	if err != nil {
		t.Fatal("bad timestamp")
	}
	local := stamp.In(time.FixedZone("test", 8*3600))
	when := url.QueryEscape(local.Format(time.RFC3339))
	scope := "?category=runtime&start=" + when + "&end=" + when + "&through=" + strconv.FormatInt(initial.Through, 10)
	diagnostics.Record("events", "error", "历史事件文件关闭失败")
	res := admin("GET", scope+"&download=1")
	var exported diagnostics.Snapshot
	if !strings.Contains(res.Header().Get("Content-Disposition"), "attachment;") || !strings.Contains(res.Header().Get("Content-Disposition"), "runtime") ||
		json.Unmarshal(res.Body.Bytes(), &exported) != nil || exported.Through != initial.Through || len(exported.Entries) != 1 || exported.Entries[0] != initial.Entries[0] {
		t.Fatal("download must use the original filtered snapshot")
	}
	future := stamp.Add(time.Hour).Format(time.RFC3339)
	if len(read("?category=runtime&start="+future).Entries) != 0 {
		t.Fatal("out-of-range records returned")
	}
	admin("DELETE", scope)
	if len(diagnostics.Recent()) != 1 || diagnostics.Recent()[0].Area != "events" || read("?category=operations").Entries[0].Action != ops.Entries[0].Action {
		t.Fatal("delete crossed selection")
	}
	admin("PATCH", "?category=runtime&limit_kib=1")
	if read("").LimitBytes != 1024 || read("?category=operations").LimitBytes != ops.LimitBytes {
		t.Fatal("limits not independent")
	}
	audit := read("?category=operations")
	if len(audit.Entries) != 4 || audit.Entries[1].Action != "请求下载日志" || audit.Entries[2].Action != "删除运行日志" || audit.Entries[3].Action != "调整日志容量" {
		t.Fatal("missing sanitized log administration actions")
	}
	admin("DELETE", "?category=operations")
	if len(read("?category=operations").Entries) != 0 || len(diagnostics.Recent()) != 1 {
		t.Fatal("clearing operations changed another log")
	}
}

func TestDiagnosticsRejectAmbiguousWrites(t *testing.T) {
	for _, req := range []struct{ method, query string }{
		{"DELETE", "?category=runtime&download=1"}, {"DELETE", "?end=2026-01-01T00:00:00Z"},
		{"PATCH", "?category=runtime&limit_kib=0"}, {"PATCH", "?category=runtime&limit_kib=65"},
		{"PATCH", "?category=runtime&limit_kib=2&limit_kib=3"}, {"PATCH", "?category=operations&limit_kib=2&start=2026-01-01T00:00:00Z"},
		{"PATCH", "?limit_kib=1"}, {"GET", "?category=runtime&download=bad"}, {"GET", "?category=runtime&limit_kib=1"},
	} {
		if got := diagnosticsRequest(t, model.RoleAdmin, req.method, req.query).Code; got != http.StatusBadRequest {
			t.Fatalf("%s failed to reject ambiguous input, status %d", req.method, got)
		}
	}
}

func TestDiagnosticsRejectInvalidLocalTimeOffsets(t *testing.T) {
	diagnostics.Clear()
	defer diagnostics.Clear()
	diagnostics.Record("talk", "error", "建立对讲失败")
	for _, raw := range []string{"2020-01-01T00:00:00+24:00", "2020-01-01T00:00:00+00:60", "2020-01-01T1:01:01Z"} {
		q := "?category=runtime&start=" + url.QueryEscape(raw)
		if diagnosticsRequest(t, model.RoleAdmin, "DELETE", q).Code != 400 || len(diagnostics.Recent()) != 1 {
			t.Fatal("invalid date must not widen a removal")
		}
	}
}
