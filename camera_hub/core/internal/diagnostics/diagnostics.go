package diagnostics

import (
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Entry is a local, bounded diagnostic event. It intentionally contains only
// a short sanitized summary and never stores credentials, URLs, SDP, or audio.
type Entry struct {
	Time  string `json:"time"`
	Area  string `json:"area"`
	Level string `json:"level"`
	Error string `json:"error"`
}

const maxEntries = 300

var ring = struct {
	sync.RWMutex
	items []Entry
}{items: make([]Entry, 0, maxEntries)}

// 外部库的错误可能包含完整媒体地址、请求头或多行 SDP。敏感行只保留错误类别。
var sensitive = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://|\bsips?:|\b(?:bearer|basic|authorization|cookie|password|passwd|access_token|token|api[_-]?key|secret|pwd)\b["']?\s*[:= ]|\bv=0(?:\s|$)|\bm=(?:audio|video)\b`)

func summary(message string) string {
	message = strings.TrimSpace(message)
	if i := strings.IndexAny(message, "\r\n"); i >= 0 {
		message = message[:i]
	}
	if loc := sensitive.FindStringIndex(message); loc != nil {
		message = message[:loc[0]] + "[已隐藏敏感内容]"
	}
	if len(message) > 240 {
		n := 240
		for n > 0 && !utf8.RuneStart(message[n]) {
			n--
		}
		message = message[:n] + "…"
	}
	return message
}

func Record(area, level, message string) {
	area = strings.TrimSpace(area)
	level = strings.TrimSpace(level)
	message = summary(message)
	if area == "" {
		area = "system"
	}
	if level == "" {
		level = "info"
	}
	if message == "" {
		message = "未知错误"
	}

	ring.Lock()
	ring.items = append(ring.items, Entry{Time: time.Now().Format(time.RFC3339), Area: area, Level: level, Error: message})
	if len(ring.items) > maxEntries {
		ring.items = ring.items[len(ring.items)-maxEntries:]
	}
	ring.Unlock()
}

func Recent() []Entry {
	ring.RLock()
	defer ring.RUnlock()
	return append([]Entry(nil), ring.items...)
}

func Clear() {
	ring.Lock()
	ring.items = ring.items[:0]
	ring.Unlock()
}
