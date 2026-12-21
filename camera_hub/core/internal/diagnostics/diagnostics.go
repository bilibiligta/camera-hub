package diagnostics

import (
	"strings"
	"sync"
	"time"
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

func Record(area, level, message string) {
	area = strings.TrimSpace(area)
	level = strings.TrimSpace(level)
	message = strings.TrimSpace(message)
	if area == "" {
		area = "system"
	}
	if level == "" {
		level = "info"
	}
	if message == "" {
		message = "未知错误"
	}
	if len(message) > 240 {
		message = message[:240] + "…"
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
