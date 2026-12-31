package api

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sync"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// A thumbnail request does not create a WebRTC session. Cache only in memory,
// bind entries to the actual adapter instance and never share across edits.
type snapshotCache struct {
	mu      sync.Mutex
	slots   chan struct{}
	entries map[string]*snapshotEntry
}
type snapshotEntry struct {
	adapter protocol.Adapter
	ready   chan struct{}
	waiters int
	cancel  context.CancelFunc
	data    []byte
	err     error
}

const snapshotTimeout = 12 * time.Second

var errSnapshot = errors.New("设备静态图暂时不可用")

func (c *snapshotCache) get(ctx context.Context, id string, adapter protocol.Adapter, capture func(context.Context) ([]byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]*snapshotEntry)
		c.slots = make(chan struct{}, 2)
	}
	e := c.entries[id]
	if e == nil || e.adapter != adapter {
		// Bound the thumbnail cache and queued cold starts even on large installations.
		if len(c.entries) >= 32 && e == nil {
			c.mu.Unlock()
			return nil, errSnapshot
		}
		// The first HTTP request may disconnect while other HA clients still wait.
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotTimeout)
		e = &snapshotEntry{adapter: adapter, ready: make(chan struct{}), cancel: cancel}
		c.entries[id] = e
		go c.run(shared, id, e, capture)
	} else {
		select {
		case <-e.ready:
			c.mu.Unlock()
			return e.data, e.err
		default:
		}
	}
	e.waiters++
	c.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-e.ready:
	}
	c.mu.Lock()
	e.waiters--
	abandoned := e.waiters == 0 && ctx.Err() != nil
	if abandoned && c.entries[id] == e {
		delete(c.entries, id)
	}
	c.mu.Unlock()
	if abandoned {
		e.cancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return e.data, e.err
}

func (c *snapshotCache) run(ctx context.Context, id string, e *snapshotEntry, capture func(context.Context) ([]byte, error)) {
	defer e.cancel()
	select {
	case c.slots <- struct{}{}:
		if ctx.Err() != nil {
			e.err = ctx.Err()
		} else {
			e.data, e.err = capture(ctx)
		}
		<-c.slots
	case <-ctx.Done():
		e.err = ctx.Err()
	}
	close(e.ready)
	keep := time.Minute
	if e.err != nil {
		keep = 5 * time.Second
	}
	if ctx.Err() != nil {
		keep = 0
	}
	time.AfterFunc(keep, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.entries[id] == e {
			delete(c.entries, id)
		}
	})
}

func (s *Server) handleEmbedSnapshot(w http.ResponseWriter, r *http.Request, id string) {
	adapter := s.hub.lookup(id)
	if adapter == nil {
		handleError(w, model.ErrNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), snapshotTimeout)
	defer cancel()
	data, err := s.snapshots.get(ctx, id, adapter, func(ctx context.Context) ([]byte, error) {
		if s.hub.lookup(id) != adapter {
			return nil, errSnapshot
		}
		return captureAdapterThumbnail(ctx, adapter)
	})
	if err != nil || s.hub.lookup(id) != adapter || ctx.Err() != nil {
		writeError(w, http.StatusBadGateway, errSnapshot)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "image/jpeg")
	_, _ = w.Write(data)
}

func captureAdapterThumbnail(ctx context.Context, adapter protocol.Adapter) ([]byte, error) {
	var src string
	var err error
	switch a := adapter.(type) {
	case protocol.NativeProvider:
		src, err = a.MediaInput(ctx, "main")
		if err != nil {
			return nil, errSnapshot
		}
		u, parseErr := url.Parse(src)
		if parseErr != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
			return nil, errSnapshot
		}
	case *protocol.XiaomiAdapter:
		src, err = a.SourceURL(ctx)
		if err != nil {
			return nil, errSnapshot
		}
	default:
		return nil, errSnapshot
	}
	return captureThumbnail(ctx, src)
}

func captureThumbnail(ctx context.Context, src string) ([]byte, error) {
	u, err := url.Parse(src)
	if err != nil || u.Scheme != "rtsp" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errSnapshot
	}
	return thumbnailJPEG(ctx, nil, "-rtsp_transport", "tcp", "-timeout", "6000000", "-allowed_media_types", "video", "-analyzeduration", "500000", "-probesize", "524288", "-i", src)
}

func thumbnailJPEG(ctx context.Context, file *os.File, input ...string) ([]byte, error) {
	process, cancel := context.WithCancel(ctx)
	defer cancel()
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "1", "-filter_threads", "1"}
	args = append(args, input...)
	args = append(args, "-an", "-frames:v", "1", "-vf", "scale=w='min(640,iw)':h='min(480,ih)':force_original_aspect_ratio=decrease", "-threads", "1", "-c:v", "mjpeg", "-q:v", "5", "-f", "image2pipe", "pipe:1")
	cmd := exec.CommandContext(process, "ffmpeg", args...)
	cmd.Stdin = file
	cmd.Env = []string{}
	for _, k := range []string{"PATH", "SystemRoot", "WINDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, errSnapshot
	}
	const maxImage = 1 << 20
	data, readErr := io.ReadAll(io.LimitReader(pipe, maxImage+1))
	if readErr != nil || len(data) > maxImage {
		cancel()
	}
	if err := cmd.Wait(); err != nil || readErr != nil || len(data) > maxImage {
		return nil, errSnapshot
	}
	dimensions, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || dimensions.Width > 640 || dimensions.Height > 480 {
		return nil, errSnapshot
	}
	return data, nil
}
