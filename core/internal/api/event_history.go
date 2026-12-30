package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"camera-hub/internal/model"
	bolt "go.etcd.io/bbolt"
)

// bbolt transactions and ordered cursors keep the archive off the live polling path.
// Events contain metadata only. Local shots have their own bounded bucket and are never sent over SSE.
const maxHistoryEvents = 100000

var eventsBucket = []byte("events.v1")
var errHistory = errors.New("事件历史暂时不可用，请检查本机存储")

type eventHistory struct {
	db       *bolt.DB
	limit    uint64
	once     sync.Once
	shots    eventCaptures
	stop     context.CancelFunc
	lifetime context.Context
}
type historyQuery struct {
	start, end     time.Time
	device, source string
	kind           model.EventType
	before         []byte
	limit          int
}
type historyPage struct {
	Events []model.Event `json:"events"`
	Next   string        `json:"next,omitempty"`
}

func openEventHistory(settings string, limit uint64) (*eventHistory, error) {
	if settings == "" || limit == 0 {
		return nil, errHistory
	}
	dir := filepath.Dir(settings)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, errHistory
	}
	path := filepath.Join(dir, "events.db")
	if s, err := os.Lstat(path); err == nil {
		if !s.Mode().IsRegular() {
			return nil, errHistory
		}
	} else if !os.IsNotExist(err) {
		return nil, errHistory
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: 300 * time.Millisecond})
	if err != nil {
		return nil, errHistory
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists(eventsBucket); err != nil {
			return err
		}
		b, err := tx.CreateBucketIfNotExists(eventImages)
		if err != nil {
			return err
		}
		return trimImages(b, time.Now())
	}); err != nil {
		db.Close()
		return nil, errHistory
	}
	ctx, stop := context.WithCancel(context.Background())
	h := &eventHistory{db: db, limit: limit, lifetime: ctx, stop: stop}
	go h.expireImages()
	return h, nil
}
func (h *eventHistory) close() {
	h.once.Do(func() {
		h.stop()
		if h.db.Close() != nil {
			recordDiagnostic("events", "error", "历史事件文件关闭失败")
		}
	})
}
func eventLabel(e model.Event) string {
	if detector, ok := e.Data["detector"].(string); ok && model.AlgorithmEvent(detector) == e.Type {
		return "local"
	}
	if e.Data["source"] == "local-model" {
		return "local"
	}
	if e.Type == model.EventGB28181Alarm || e.Data["source"] != nil {
		return "native"
	}
	return "unknown"
}
func eventMetadata(e model.Event) model.Event {
	d := make(map[string]any, 5)
	if detector, ok := e.Data["detector"].(string); ok && model.AlgorithmEvent(detector) == e.Type {
		d["detector"] = detector
	}
	if src, ok := e.Data["source"].(string); ok {
		switch src {
		case "onvif", "xm", "gb28181", "xiaomi", "rtsp", "local-model", "native":
			d["source"] = src
		}
	}
	if ch, ok := e.Data["channel"].(int); ok && ch >= 0 && ch <= 65535 {
		d["channel"] = ch
	}
	for _, field := range []string{"channel_id", "priority", "method"} {
		if v, ok := e.Data[field].(string); ok && len(v) > 0 && len(v) <= 32 && validDeviceID.MatchString(v) {
			d[field] = v
		}
	}
	for _, field := range []string{"score", "confidence"} {
		if n, ok := e.Data[field].(float64); ok && n >= 0 && n <= 1 {
			d[field] = n
		}
	}
	e.Data = d
	return e
}
func historyKey(stamp time.Time, n uint64) []byte {
	var key [16]byte
	binary.BigEndian.PutUint64(key[:8], uint64(stamp.UnixNano())^(uint64(1)<<63))
	binary.BigEndian.PutUint64(key[8:], n)
	return key[:]
}
func (h *eventHistory) append(event model.Event) error {
	if len(event.DeviceID) > 128 || !validDeviceID.MatchString(event.DeviceID) || !event.Type.Known() {
		return errHistory
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}
	if !time.Unix(0, event.Timestamp.UnixNano()).Equal(event.Timestamp) {
		return errHistory
	}
	data, err := json.Marshal(eventMetadata(event))
	if err != nil {
		return errHistory
	}
	return h.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(eventsBucket)
		id, err := b.NextSequence()
		if err != nil {
			return err
		}
		if err := b.Put(historyKey(event.Timestamp, id), data); err != nil {
			return err
		}
		if id > h.limit {
			c := b.Cursor()
			if k, _ := c.First(); k != nil {
				if err := dropImage(tx.Bucket(eventImages), k); err != nil {
					return err
				}
				return c.Delete()
			}
		}
		return nil
	})
}

func (h *eventHistory) list(ctx context.Context, q historyQuery) (historyPage, error) {
	page := historyPage{Events: []model.Event{}}
	err := h.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(eventsBucket).Cursor()
		var lower, upper []byte
		if !q.start.IsZero() {
			lower = historyKey(q.start, 0)
		}
		if !q.end.IsZero() {
			upper = historyKey(q.end, math.MaxUint64)
		}
		if len(q.before) > 0 && (len(upper) == 0 || bytes.Compare(q.before, upper) < 0) {
			upper = q.before
		}
		k, v := c.Last()
		if len(upper) > 0 {
			k, _ = c.Seek(upper)
			if k == nil {
				k, v = c.Last()
			} else {
				k, v = c.Prev()
			}
		}
		var lastKey []byte
		for ; k != nil && bytes.Compare(k, lower) >= 0; k, v = c.Prev() {
			if err := ctx.Err(); err != nil {
				return err
			}
			var e model.Event
			if len(k) != 16 || json.Unmarshal(v, &e) != nil {
				return errHistory
			}
			if q.device != "" && q.device != e.DeviceID || q.kind != "" && q.kind != e.Type || q.source != "" && q.source != eventLabel(e) {
				continue
			}
			if len(page.Events) >= q.limit {
				page.Next = hex.EncodeToString(lastKey)
				break
			}
			page.Events = append(page.Events, e)
			lastKey = k
		}
		return nil
	})
	return page, err
}

func parseHistory(values url.Values) (historyQuery, error) {
	q := historyQuery{limit: 100, device: values.Get("device_id"), kind: model.EventType(values.Get("type")), source: values.Get("source")}
	if values.Get("history") != "1" || (q.kind != "" && !q.kind.Known()) || len(q.device) > 128 || (q.device != "" && !validDeviceID.MatchString(q.device)) {
		return q, model.ErrUnsupported
	}
	switch q.source {
	case "", "native", "local", "unknown":
	default:
		return q, model.ErrUnsupported
	}
	if raw := values.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > recentEventLimit {
			return q, model.ErrUnsupported
		}
		q.limit = n
	}
	if raw := values.Get("before"); raw != "" {
		if len(raw) != 32 {
			return q, model.ErrUnsupported
		}
		b, err := hex.DecodeString(raw)
		if err != nil {
			return q, model.ErrUnsupported
		}
		q.before = b
	}
	for name, target := range map[string]*time.Time{"start": &q.start, "end": &q.end} {
		if value := values.Get(name); value != "" {
			t, err := time.Parse(time.RFC3339Nano, value)
			if err != nil || !time.Unix(0, t.UnixNano()).Equal(t) {
				return q, model.ErrUnsupported
			}
			*target = t
		}
	}
	if !q.end.IsZero() && q.end.Before(q.start) {
		return q, model.ErrUnsupported
	}
	return q, nil
}

func (h *Hub) historyStore() *eventHistory {
	h.recentMu.RLock()
	defer h.recentMu.RUnlock()
	return h.history
}
func (h *Hub) restoreHistory(ctx context.Context) {
	h.recentMu.Lock()
	defer h.recentMu.Unlock()
	if h.config == nil || h.config.SettingsFile == "" || h.history != nil {
		return
	}
	db, err := openEventHistory(h.config.SettingsFile, maxHistoryEvents)
	if err == nil {
		var page historyPage
		page, err = db.list(ctx, historyQuery{limit: recentEventLimit})
		if err == nil {
			slices.Reverse(page.Events)
			h.recentEvents = page.Events
			h.history = db
			return
		}
		db.close()
	}
	recordDiagnostic("events", "error", "无法打开历史事件存储，实时告警仍可用")
}
func (s *Server) serveEventHistory(w http.ResponseWriter, r *http.Request) {
	filter, err := parseHistory(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请检查设备、来源、事件类型、时间范围和分页参数"))
		return
	}
	store := s.hub.historyStore()
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, errHistory)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	page, err := store.list(ctx, filter)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errHistory)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, page)
}
