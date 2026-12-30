package record

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
	"github.com/abema/go-mp4"
)

func TestWindowIsExplicitAndTemporary(t *testing.T) {
	r, a, admin := testRecorder(t)
	if err := r.safety.SetAutomation(admin, true); err != nil {
		t.Fatal(err)
	}
	a.latency = time.Minute
	p, _ := r.Plan("test")
	r.reconcile(t.Context(), time.Now())
	buffering := func() bool {
		data, _ := json.Marshal(r.Status("test"))
		return bytes.Contains(data, []byte(`"buffering":true`))
	}
	if buffering() {
		t.Fatal("old plan started continuous capture")
	}
	p.EventWindowEnabled = true
	if err := r.SavePlan(p, nil); err != nil {
		t.Fatal(err)
	}
	r.reconcile(t.Context(), time.Now())
	if !buffering() {
		t.Fatal("explicit event plan did not start a ring")
	}
	if r.Status("test").Active {
		t.Fatal("temporary buffer counted as an archived recording")
	}
	p.DisableEvents = true
	if err := r.SavePlan(p, nil); err != nil {
		t.Fatal(err)
	}
	if buffering() {
		t.Fatal("disabled event plan still collecting")
	}
	p.DisableEvents = false
	p.EventPostSeconds = 300
	p.EventPreSeconds = 0
	if err := r.SavePlan(p, nil); err != nil {
		t.Fatal(err)
	}
	r.reconcile(t.Context(), time.Now())
	if buffering() {
		t.Fatal("zero pre-roll should never open a stream")
	}
	p.EventPreSeconds = 150
	if err := r.SavePlan(p, nil); err != nil {
		t.Fatal(err)
	}
	r.reconcile(t.Context(), time.Now())
	r.safety.StopAll()
	r.reconcile(t.Context(), time.Now())
	if buffering() {
		t.Fatal("safety stop must synchronously cancel private capture")
	}
}

func TestEventWindowMedia(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires ffmpeg")
	}
	r, a, admin := testRecorder(t)
	r.config.Audio = true
	if err := r.safety.SetAutomation(admin, true); err != nil {
		t.Fatal(err)
	}
	pre, post := 4, 3
	if os.Getenv("CAMERA_HUB_TEST_FULL_WINDOW") == "1" {
		pre, post = 150, 150
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Duration(pre+post+24)*time.Second)
	defer cancel()
	// The pre-trigger interval is dark, remaining frames bright. Audio is always present.
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		cmd := exec.CommandContext(req.Context(), "ffmpeg", "-nostdin", "-v", "error", "-re", "-f", "lavfi", "-i",
			fmt.Sprintf("color=black:size=160x90:rate=10,drawbox=color=white:t=fill:enable='gte(t,%d)'", pre),
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=16000", "-t", fmt.Sprint(pre+post+15),
			"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "10", "-c:a", "aac", "-f", "mpegts", "-flush_packets", "1", "pipe:1")
		cmd.Env = recordEnv()
		cmd.Stdout = w
		_ = cmd.Run()
	}))
	defer source.Close()
	defer r.ForceStopAll()
	a.source = source.URL
	p, _ := r.Plan("test")
	p.Audio = true
	p.EventWindowEnabled = true
	if pre != 150 {
		p.EventPreSeconds = pre
		p.EventPostSeconds = post
	}
	if err := r.SavePlan(p, nil); err != nil {
		t.Fatal(err)
	}
	r.reconcile(ctx, time.Now())
	events := make(chan model.Event, 3)
	go NewMotionRecordSupervisor(r, r.safety, r.config).Run(ctx, events)
	wait := func(check func() bool) {
		t.Helper()
		for !check() {
			select {
			case <-ctx.Done():
				t.Fatalf("waiting for ring or clip: %+v", r.Status("test"))
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	wait(func() bool {
		b, _ := json.Marshal(r.Status("test"))
		var status struct {
			Seconds int `json:"buffered_seconds"`
		}
		_ = json.Unmarshal(b, &status)
		return status.Seconds >= pre
	})
	if list, _ := ListRecordings(r.config.Dir); len(list) != 0 {
		t.Fatal("temporary media visible before trigger")
	}
	events <- model.Event{DeviceID: "test", Type: model.EventAreaIntrusion, Timestamp: time.Now()}
	events <- model.Event{DeviceID: "test", Type: model.EventMotion, Timestamp: time.Now()}
	var records []RecordingInfo
	wait(func() bool { records, _ = ListRecordings(r.config.Dir); return len(records) > 0 })
	if warning := r.Status("test").AudioWarning; warning != "" {
		t.Fatalf("incorrect audio warning for AAC source: %s", warning)
	}
	r.ForceStopAll()
	if len(records) != 1 {
		t.Fatalf("duplicate trigger clips: %d", len(records))
	}
	path := filepath.Join(r.config.Dir, "test", records[0].Name)
	read := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, "ffmpeg", append([]string{"-v", "error", "-i", path}, args...)...)
		cmd.Env = recordEnv()
		data, err := cmd.Output()
		if err != nil {
			t.Fatal("cannot decode archived clip")
		}
		return data
	}
	frames := read("-map", "0:v:0", "-vf", "scale=1:1,format=gray", "-f", "rawvideo", "pipe:1")
	audio := read("-map", "0:a:0", "-ac", "1", "-ar", "8000", "-f", "s16le", "pipe:1")
	expected := (pre + post) * 10
	t.Logf("selected %ds + %ds, decoded video %.1fs, audio %.3fs", pre, post, float64(len(frames))/10, float64(len(audio))/16000)
	if len(frames) < expected-13 || len(frames) > expected+8 || frames[0] > 70 || frames[len(frames)-1] < 180 {
		t.Fatalf("pre/post evidence or duration invalid: %d video frames", len(frames))
	}
	if frames[(pre-2)*10] > 70 || frames[(pre+1)*10] < 180 {
		t.Fatal("trigger transition not near its expected position")
	}
	if diff := len(audio)/1600 - len(frames); diff < -5 || diff > 5 {
		t.Fatalf("audio/video duration mismatch: %d tenths", diff)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".event-") {
			t.Fatal("private buffer not removed")
		}
	}
}

func TestInterruptedSilentWindow(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires ffmpeg")
	}
	r, adapter, admin := testRecorder(t)
	r.config.Audio = true
	if err := r.safety.SetAutomation(admin, true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		cmd := exec.CommandContext(req.Context(), "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
			"testsrc2=size=80x64:rate=4", "-t", "6", "-c:v", "libx264", "-preset", "ultrafast", "-g", "4", "-f", "mpegts", "pipe:1")
		cmd.Stdout, cmd.Env = w, recordEnv()
		_ = cmd.Run()
	}))
	defer source.Close()
	defer r.ForceStopAll()
	adapter.source = source.URL
	p, _ := r.Plan("test")
	p.Audio, p.EventWindowEnabled = true, true
	r.SetPlan(p)
	r.triggerWindow(ctx, "test", time.Now())
	for r.Status("test").Buffering {
		select {
		case <-ctx.Done():
			t.Fatal("buffer still active after source ended")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if s := r.Status("test"); s.AudioWarning != audioMissing || s.Failure == "" {
		t.Fatalf("missing audio or interrupted buffer not reported: %+v", s)
	}
	if list, err := ListRecordings(r.config.Dir); err != nil || len(list) != 0 {
		t.Fatal("incomplete pre-roll was published as a complete event")
	}
}

func TestLongEventMediaBoundary(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires FFmpeg")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	r, _, _ := testRecorder(t)
	tmp, dir := t.TempDir(), t.TempDir()
	// 用黑白两段模拟跨 30 分钟边界的稀疏关键帧，离线生成，不等实际时长。
	parts := []cachePart{{name: "part000000000.mp4", to: 1799 * time.Second}, {name: "part000000001.mp4", from: 1799 * time.Second, to: 1815 * time.Second}}
	for i, p := range parts {
		color := []string{"black", "white"}[i]
		cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "color="+color+":size=64x64:rate=1", "-frames:v", fmt.Sprint(int((p.to-p.from)/time.Second)), "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-g", "4", "-movflags", "+frag_keyframe+empty_moov+default_base_moof", filepath.Join(tmp, p.name))
		cmd.Env = recordEnv()
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	}
	origin := time.Now()
	b := &eventBuffer{plan: model.RecordingPlan{DeviceID: "test", EventPreSeconds: 150, EventPostSeconds: 150}, start: origin, trigger: origin.Add(1665 * time.Second)}
	var frames []byte
	archive := func(from, to time.Duration) error {
		name, err := archiveWindow(ctx, tmp, dir, parts, from, to, origin.Add(from))
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", filepath.Join(dir, name), "-vf", "scale=1:1,format=gray", "-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1")
		cmd.Env = recordEnv()
		raw, err := cmd.Output()
		if err != nil {
			return err
		}
		if len(raw) > 1800 {
			t.Fatal("clip exceeded 30 minutes")
		}
		frames = append(frames, raw...)
		return nil
	}
	for i := range parts {
		if _, err := r.advanceWindow(b, origin, parts[i].from, 1815*time.Second, archive, parts[i:]...); err != nil {
			t.Fatal(err)
		}
	}
	if len(frames) != 1815 || frames[1798] > 70 || frames[1799] < 180 || !b.trigger.IsZero() {
		t.Fatalf("split lost or duplicated media: %d frames", len(frames))
	}
}

func TestSealedWindowSurvivesCaptureStop(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires FFmpeg")
	}
	r, _, _ := testRecorder(t)
	tmp, dir := t.TempDir(), t.TempDir()
	part := cachePart{name: "part000000000.mp4", to: 4 * time.Second}
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
		"testsrc2=size=64x64:rate=4", "-frames:v", "16", "-c:v", "libx264", "-preset", "ultrafast", "-g", "4", filepath.Join(tmp, part.name))
	cmd.Env = recordEnv()
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	origin := time.Now()
	b := &eventBuffer{plan: model.RecordingPlan{DeviceID: "test", EventPreSeconds: 2, EventPostSeconds: 2}, start: origin, trigger: origin.Add(2 * time.Second)}
	capture, stop := context.WithCancel(t.Context())
	defer stop()
	seal, finishSeal := archiveContext(capture)
	defer finishSeal()
	_, err := r.advanceWindow(b, origin, 0, part.to, func(from, to time.Duration) error {
		// The entire window is sealed. Capture stops just before local remux.
		stop()
		name, err := archiveWindow(seal, tmp, dir, []cachePart{part}, from, to, origin)
		if err != nil {
			return err
		}
		read := exec.CommandContext(t.Context(), "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-i", filepath.Join(dir, name), "-vf", "scale=1:1,format=gray", "-f", "rawvideo", "pipe:1")
		read.Env = recordEnv()
		frames, err := read.Output()
		if err != nil || len(frames) != 16 {
			t.Fatalf("sealed event lost frames: %d, %v", len(frames), err)
		}
		return nil
	}, part)
	if err != nil || !b.trigger.IsZero() {
		t.Fatalf("completed event lost on stop: %v", err)
	}
}

func TestRollingBFrameMediaClock(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires FFmpeg")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tmp, dir := t.TempDir(), t.TempDir()
	run := func(input []byte, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, "ffmpeg", args...)
		cmd.Dir, cmd.Env = tmp, recordEnv()
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// A two-frame decode delay is conspicuous at 1 fps. Each closed GOP has
	// exactly seven frames even though the requested rolling interval is 2s.
	source := run(nil, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=64x64:rate=1:duration=21",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "7", "-bf", "2", "-sc_threshold", "0", "-f", "mpegts", "pipe:1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(source)
	}))
	defer server.Close()
	args, err := segmentArgs(server.URL, "", 2, false, true)
	if err != nil {
		t.Fatal(err)
	}
	var parts []cachePart
	for i, line := range strings.Split(strings.TrimSpace(string(run(nil, args...))), "\n") {
		p, ok := parsePart(line)
		if !ok || p.from != time.Duration(i)*7*time.Second || p.to != time.Duration(i+1)*7*time.Second {
			t.Fatalf("wrong rolling timeline at GOP %d: %v to %v", i, p.from, p.to)
		}
		parts = append(parts, p)
	}
	if len(parts) != 3 {
		t.Fatalf("expected three closed GOPs, got %d", len(parts))
	}
	name, err := archiveWindow(ctx, tmp, dir, parts, 0, 21*time.Second, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	decode := func(input []byte, path string) []byte {
		return run(input, "-v", "error", "-xerror", "-i", path, "-map", "0:v:0", "-pix_fmt", "yuv420p", "-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1")
	}
	want := decode(source, "pipe:0")
	got := decode(nil, filepath.Join(dir, name))
	if len(want) != 21*64*64*3/2 || !bytes.Equal(got, want) {
		t.Fatalf("rolling archive changed frames: %d bytes, expected %d", len(got), len(want))
	}
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	headers, err := mp4.ExtractBoxesWithPayload(f, nil, []mp4.BoxPath{{mp4.BoxTypeMoov(), mp4.BoxTypeMvhd()}})
	if err != nil || len(headers) != 1 {
		t.Fatalf("invalid movie header: %v", err)
	}
	movie := headers[0].Payload.(*mp4.Mvhd)
	if movie.Timescale == 0 || movie.GetDuration() != 21*uint64(movie.Timescale) {
		t.Fatalf("unexpected archive duration: %d/%d seconds", movie.GetDuration(), movie.Timescale)
	}
}
