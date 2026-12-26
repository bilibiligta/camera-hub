package record

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestWeeklySegmentMedia(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires ffmpeg")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	// Generate 125 seconds of synthetic media without waiting in real time.
	source := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
		"testsrc2=size=80x64:rate=2", "-t", "125", "-c:v", "libx264", "-preset", "ultrafast", "-g", "2", "-f", "mpegts", "pipe:1")
	source.Env = recordEnv()
	data, err := source.Output()
	if err != nil {
		t.Fatal("cannot create synthetic media")
	}
	r, adapter, admin := testRecorder(t)
	r.config.Audio = true
	if err := r.safety.SetAutomation(admin, true); err != nil {
		t.Fatal(err)
	}
	started := make(chan *recording, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		item := r.active["test"]
		r.mu.Unlock()
		select {
		case started <- item:
		case <-req.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(data)
	}))
	defer server.Close()
	defer r.ForceStopAll()
	adapter.source = server.URL
	p, _ := r.Plan("test")
	p.Audio = true       // The synthetic source has no audio. Keep its video, but report the gap.
	p.SegmentMinutes = 1 // Override the 1-second test default.
	all := Weekdays{0, 1, 2, 3, 4, 5, 6}
	s := Schedule{Enabled: true, Periods: []SchedulePeriod{
		{Days: all, Start: "00:00", End: "12:00"},
		{Days: all, Start: "12:00", End: "00:00"},
	}}
	if err := r.SavePlan(p, &s); err != nil {
		t.Fatal(err)
	}
	r.reconcile(ctx, time.Now())
	select {
	case item := <-started:
		if item == nil || item.kind != "schedule" {
			t.Fatal("missing scheduled recording")
		}
		select {
		case <-item.done:
		case <-ctx.Done():
			t.Fatal("scheduled recording did not finish")
		}
	case <-ctx.Done():
		t.Fatal("no scheduled request")
	}
	files, err := ListRecordings(r.Config().Dir)
	if status := r.Status("test"); status.AudioWarning != audioMissing || status.Failure == "" {
		t.Fatalf("missing audio or unexpected end of stream not reported: %+v", status)
	}
	if err != nil || len(files) != 3 {
		t.Fatalf("expected three completed segments, got %d", len(files))
	}
	var frames []int
	for _, f := range files {
		path := filepath.Join(r.Config().Dir, f.DeviceID, f.Name)
		cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-i", path,
			"-vf", "scale=1:1,format=gray", "-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1")
		cmd.Env = recordEnv()
		data, err := cmd.Output()
		if err != nil {
			t.Fatal("cannot decode segment")
		}
		frames = append(frames, len(data))
	}
	slices.Sort(frames)
	if !slices.Equal(frames, []int{10, 120, 120}) {
		t.Fatalf("wrong segment lengths at 2 fps: %v", frames)
	}
	// The source ended early. The next scheduler pass must reopen it and
	// retain the previous files even if the new run starts in the same second.
	r.reconcile(ctx, time.Now())
	select {
	case next := <-started:
		if next == nil || next.kind != "schedule" {
			t.Fatal("unexpected recording after reconnect")
		}
		select {
		case <-next.done:
		case <-ctx.Done():
			t.Fatal("reconnected source did not finish")
		}
	case <-ctx.Done():
		t.Fatal("scheduled recording did not reconnect")
	}
	after, err := ListRecordings(r.Config().Dir)
	if err != nil || len(after) != 6 {
		t.Fatalf("reconnect failed to retain both sets of segments: %d", len(after))
	}
	p.Audio = false
	if err := r.SavePlan(p, nil); err != nil || r.Status("test").AudioWarning != "" {
		t.Fatal("audio warning remained after disabling audio")
	}
}
