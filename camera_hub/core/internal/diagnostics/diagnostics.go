// Package diagnostics keeps two independent, bounded in-memory logs.
package diagnostics

import (
	"encoding/json"
	"sync"
	"time"
)

const (
	maxEntries      = 300
	defaultLimitKiB = 32
	MaxLimitKiB     = 64
)

// Entry is populated only by Record and RecordAction. No free-form metadata.
type Entry struct {
	Time       string `json:"time"`
	Area       string `json:"area"`
	Level      string `json:"level"`
	Error      string `json:"error,omitempty"`
	Action     string `json:"action,omitempty"`
	Result     string `json:"result,omitempty"`
	DurationMS *int64 `json:"duration_ms,omitempty"`
}

type item struct {
	entry    Entry
	at       time.Time
	sequence int64
	size     int
}

// Filter includes both endpoints. Through protects a reviewed selection from
// new arrivals even if two events have the same displayed second.
type Filter struct {
	Start, End time.Time
	Through    int64
}

func (f Filter) matches(i item) bool {
	return (f.Through == 0 || i.sequence <= f.Through) &&
		(f.Start.IsZero() || !i.at.Before(f.Start)) && (f.End.IsZero() || !i.at.After(f.End))
}

// UsedBytes counts the UTF-8 JSON records in the entire category, without
// response metadata or separators. Through is a string for lossless JS use.
type Snapshot struct {
	Category   string  `json:"category"`
	Entries    []Entry `json:"entries"`
	Through    int64   `json:"through,string"`
	Total      int     `json:"total"`
	UsedBytes  int     `json:"used_bytes"`
	LimitBytes int     `json:"limit_bytes"`
	MaxEntries int     `json:"max_entries"`
}

type Log struct {
	mu          sync.RWMutex
	category    string
	items       []item
	sequence    int64
	used, limit int
}

func newLog(category string) *Log {
	return &Log{category: category, limit: defaultLimitKiB * 1024}
}

var (
	Runtime    = newLog("runtime")
	Operations = newLog("operations")
)

func (l *Log) add(e Entry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now().UTC()
	e.Time = now.Format(time.RFC3339)
	data, _ := json.Marshal(e)
	l.sequence = max(l.sequence+1, now.UnixNano())
	l.items = append(l.items, item{e, now.Truncate(time.Second), l.sequence, len(data)})
	l.used += len(data)
	l.trim()
}

func (l *Log) trim() {
	for len(l.items) > maxEntries || l.used > l.limit {
		l.used -= l.items[0].size
		l.items[0] = item{}
		l.items = l.items[1:]
	}
}

func (l *Log) SetLimitKiB(n int) bool {
	if n < 1 || n > MaxLimitKiB {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit = n * 1024
	l.trim()
	return true
}

func (l *Log) Read(f Filter) Snapshot {
	l.mu.RLock()
	defer l.mu.RUnlock()
	s := Snapshot{
		Category: l.category, Through: l.sequence, Total: len(l.items),
		UsedBytes: l.used, LimitBytes: l.limit, MaxEntries: maxEntries,
		Entries: make([]Entry, 0, len(l.items)),
	}
	if f.Through > 0 && f.Through < s.Through {
		s.Through = f.Through
	}
	for _, i := range l.items {
		if f.matches(i) {
			s.Entries = append(s.Entries, i.entry)
		}
	}
	return s
}

func (l *Log) Remove(f Filter) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.items[:0]
	for _, i := range l.items {
		if f.matches(i) {
			l.used -= i.size
			continue
		}
		kept = append(kept, i)
	}
	removed := len(l.items) - len(kept)
	clear(l.items[len(kept):])
	l.items = kept
	return removed
}

// Recent and Clear retain their original runtime-only semantics.
func Recent() []Entry { return Runtime.Read(Filter{}).Entries }
func Clear()          { Runtime.Remove(Filter{}) }
