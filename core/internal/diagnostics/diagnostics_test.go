package diagnostics

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSensitiveSummaries(t *testing.T) {
	Clear()
	defer Clear()
	for _, raw := range []string{"失败 rtsp://u:private@host/path", "失败 Authorization: Bearer private", "失败 token=private", "失败\r\nm=audio private", "失败 \"password\":\"private\"", "失败 sip:private@example.invalid", "失败 v=0\nprivate"} {
		Record("talk", "error", raw)
	}
	for _, entry := range Recent() {
		if strings.Contains(entry.Error, "private") || !strings.HasPrefix(entry.Error, "失败") {
			t.Fatal("unsafe or unhelpful diagnostic")
		}
	}
	if !utf8.ValidString(summary("a" + strings.Repeat("测", 100))) {
		t.Fatal("invalid utf8")
	}
	if summary("SIP 503 Transport failure") != "SIP 503 Transport failure" {
		t.Fatal("lost status code")
	}
}
