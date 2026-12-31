package api

import (
	"bytes"
	"camera-hub/internal/record"
	"context"
	"encoding/json"
	"image/jpeg"
	"net/http"
	"strconv"
	"sync"
	"time"

	"camera-hub/internal/model"
	bolt "go.etcd.io/bbolt"
)

var eventImages = []byte("event-jpeg.v1")

const (
	imageLifetime = 7 * 24 * time.Hour
	imageLimit    = 256
	imageBytes    = 128 << 10
)

// Reuse the ordered event key, not a camera URL or a client-supplied file path.
func eventKey(tx *bolt.Tx, e model.Event) []byte {
	start := historyKey(e.Timestamp, 0)
	c := tx.Bucket(eventsBucket).Cursor()
	for k, v := c.Seek(start); bytes.HasPrefix(k, start[:8]); k, v = c.Next() {
		var saved model.Event
		if json.Unmarshal(v, &saved) == nil && saved.DeviceID == e.DeviceID && saved.Type == e.Type && saved.Timestamp.Equal(e.Timestamp) {
			return k
		}
	}
	return nil
}

// Sequence is the live image count. Never scan all JPEG values on an event.
func dropImage(b *bolt.Bucket, key []byte) error {
	if b.Get(key) == nil {
		return nil
	}
	if err := b.Delete(key); err != nil {
		return err
	}
	if b.Sequence() > 0 {
		return b.SetSequence(b.Sequence() - 1)
	}
	return nil
}
func trimImages(b *bolt.Bucket, now time.Time) error {
	cutoff := historyKey(now.Add(-imageLifetime), 0)
	for {
		k, _ := b.Cursor().First()
		if k == nil || (b.Sequence() <= imageLimit && bytes.Compare(k, cutoff) >= 0) {
			return nil
		}
		if err := dropImage(b, k); err != nil {
			return err
		}
	}
}

// Drop expired entries even on an idle hub. Read checks enforce the exact TTL.
func (h *eventHistory) expireImages() {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-h.lifetime.Done():
			return
		case now := <-ticker.C:
			_ = h.db.Update(func(tx *bolt.Tx) error { return trimImages(tx.Bucket(eventImages), now) })
		}
	}
}

func (h *eventHistory) saveImage(e model.Event, data []byte) error {
	if len(data) > imageBytes {
		return errSnapshot
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > 640 || cfg.Height > 480 {
		return errSnapshot
	}
	return h.db.Update(func(tx *bolt.Tx) error {
		k := eventKey(tx, e)
		if k == nil {
			return errHistory
		}
		b := tx.Bucket(eventImages)
		if b.Get(k) == nil {
			if err := b.SetSequence(b.Sequence() + 1); err != nil {
				return err
			}
			if err := b.Put(k, data); err != nil {
				return err
			}
		}
		return trimImages(b, time.Now())
	})
}

func (h *eventHistory) media(e model.Event, image bool) ([]byte, error) {
	var data []byte
	err := h.db.View(func(tx *bolt.Tx) error {
		k := eventKey(tx, e)
		if k == nil {
			return model.ErrNotFound
		}
		if image {
			if time.Since(e.Timestamp) > imageLifetime {
				return model.ErrNotFound
			}
			data = bytes.Clone(tx.Bucket(eventImages).Get(k))
			if len(data) == 0 {
				return model.ErrNotFound
			}
		}
		return nil
	})
	return data, err
}

type eventCaptures struct {
	mu      sync.Mutex
	pending map[string][]model.Event
	last    map[string]time.Time
}

// No background streams, queued cold starts or minute-old embed cache entries.
// Simultaneous alarms on one camera share just the frame currently being acquired.
func (h *Hub) captureEventImage(ctx context.Context, e model.Event) {
	if e.Type == model.EventGB28181Alarm { // unclassified GB alerts never initiate a stream
		return
	}
	store := h.historyStore()
	age := time.Since(e.Timestamp)
	if store == nil || ctx.Err() != nil || !e.Type.Known() || age > 5*time.Second || age < -5*time.Second || h.safety.Snapshot().SafetyStopped {
		return
	}
	id := e.DeviceID
	a := h.lookup(id)
	if a == nil {
		return
	}
	s := &store.shots
	s.mu.Lock()
	if s.pending == nil {
		s.pending = make(map[string][]model.Event)
		s.last = make(map[string]time.Time)
	}
	if pending := s.pending[id]; len(pending) > 0 {
		if len(pending) < 16 && time.Since(s.last[id]) < time.Second {
			s.pending[id] = append(pending, e)
		}
		s.mu.Unlock()
		return
	}
	if len(s.pending) >= 2 || time.Since(s.last[id]) < 3*time.Second {
		s.mu.Unlock()
		return
	}
	if len(s.last) >= 1024 {
		for k, t := range s.last {
			if time.Since(t) > time.Minute {
				delete(s.last, k)
			}
		}
	}
	s.last[id] = time.Now()
	s.pending[id] = []model.Event{e}
	s.mu.Unlock()
	go func() {
		job, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		unhook := context.AfterFunc(store.lifetime, cancel)
		defer unhook()
		var data []byte
		var err error
		if store.lifetime.Err() == nil && h.lookup(id) == a && !h.safety.Snapshot().SafetyStopped {
			data, err = captureAdapterThumbnail(job, a)
		}
		s.mu.Lock()
		batch := s.pending[id]
		delete(s.pending, id)
		s.mu.Unlock()
		if len(data) == 0 || err != nil || job.Err() != nil || h.lookup(id) != a || h.safety.Snapshot().SafetyStopped {
			return
		}
		for _, event := range batch {
			_ = store.saveImage(event, data)
		}
	}()
}

func (s *Server) handleEventMedia(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, model.ErrUnsupported)
		return
	}
	q := r.URL.Query()
	stamp, err := time.Parse(time.RFC3339Nano, q.Get("at"))
	e := model.Event{DeviceID: q.Get("device_id"), Type: model.EventType(q.Get("type")), Timestamp: stamp}
	image := q.Get("kind") == "image"
	frame := q.Get("kind") == "frame"
	if err != nil || !validDeviceID.MatchString(e.DeviceID) || !e.Type.Known() || (!image && !frame && q.Get("kind") != "recording") {
		writeError(w, http.StatusBadRequest, model.ErrUnsupported)
		return
	}
	store := s.hub.historyStore()
	if store == nil {
		handleError(w, model.ErrNotFound)
		return
	}
	data, err := store.media(e, image)
	if err != nil {
		handleError(w, model.ErrNotFound)
		return
	}
	if image {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(data)
		return
	}
	// Only an explicit request may start an archive decoder. Do not touch the
	// camera, extend thumbnail retention or accept a client-provided file path.
	if frame {
		if time.Since(stamp) > imageLifetime {
			handleError(w, model.ErrNotFound)
			return
		}
		if !s.archiveFrame.CompareAndSwap(false, true) {
			writeError(w, 429, errSnapshot)
			return
		}
		defer s.archiveFrame.Store(false)
	}
	recorder := s.hub.Recorder()
	dir := recorder.Config().Dir
	name, offset, ok := recorder.EventRecording(e.DeviceID, stamp)
	if !ok {
		handleError(w, model.ErrNotFound)
		return
	}
	if frame {
		if dir != recorder.Config().Dir || recorder.IsWriting(dir, e.DeviceID, name) {
			handleError(w, model.ErrNotFound)
			return
		}
		file, err := record.OpenRecording(dir, e.DeviceID, name)
		if err != nil {
			handleError(w, model.ErrNotFound)
			return
		}
		defer file.Close()
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		jpegData, err := thumbnailJPEG(ctx, file, "-ss", strconv.FormatFloat(offset.Seconds(), 'f', 6, 64), "-protocol_whitelist", "fd", "-i", "fd:")
		if err != nil || ctx.Err() != nil {
			handleError(w, model.ErrNotFound)
			return
		}
		if _, err := store.media(e, false); err != nil || !s.auth.sessionActive(r.Header.Get("Authorization")) || dir != recorder.Config().Dir {
			handleError(w, model.ErrNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegData)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "offset": offset.Seconds()})
}
