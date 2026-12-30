package record

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestEventRecordingUsesSegmentTimeline(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires FFmpeg")
	}
	r, _, _ := testRecorder(t)
	dir, err := prepareDirectory(r.Config().Dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Truncate(time.Second).Add(-time.Hour)
	prefix := start.Format("20060102_150405") + "_ABCDEFGHIJKL_"
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-nostdin", "-f", "lavfi", "-i", "color=size=64x64:rate=1:duration=20", "-c:v", "libx264", "-g", "1", "-f", "segment", "-segment_time", "10", "-reset_timestamps", "1", prefix+"%06d.mp4")
	cmd.Dir, cmd.Env = dir, recordEnv()
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	first, second := prefix+"000000.mp4", prefix+"000001.mp4"
	stop := start.Add(10 * time.Second)
	if err := os.Chtimes(filepath.Join(dir, first), stop, stop); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		at     int
		name   string
		offset int
	}{{-1, "", 0}, {3, first, 3}, {10, second, 0}, {16, second, 6}, {21, "", 0}} {
		name, offset, ok := r.EventRecording("test", start.Add(time.Duration(tc.at)*time.Second))
		if ok != (tc.name != "") || name != tc.name || offset != time.Duration(tc.offset)*time.Second {
			t.Fatalf("unexpected playback for second %d: %q %v", tc.at, name, offset)
		}
	}
	r.active["test"] = &recording{prefix: prefix}
	defer delete(r.active, "test")
	if _, _, ok := r.EventRecording("test", stop.Add(time.Second)); ok {
		t.Fatal("exposed unsealed segment")
	}
}
