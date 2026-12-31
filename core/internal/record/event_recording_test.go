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

func TestEventRecordingAfterRetention(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires FFmpeg")
	}
	for _, format := range []string{"mp4", "fragmented", "bframes", "bframes-no-index"} {
		t.Run(format, func(t *testing.T) {
			r, _, _ := testRecorder(t)
			dir, err := prepareDirectory(r.Config().Dir, "test")
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now().Truncate(time.Second).Add(-time.Hour)
			prefix := start.Format("20060102_150405") + "_ABCDEFGHIJKL_"
			args := []string{"-v", "error", "-nostdin", "-f", "lavfi", "-i", "testsrc2=size=64x64:rate=4:duration=20"}
			bframes := "0"
			if format == "bframes" || format == "bframes-no-index" {
				args = append(args, "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=20", "-c:a", "aac")
				bframes = "2"
			}
			args = append(args, "-c:v", "libx264", "-g", "4", "-bf", bframes, "-sc_threshold", "0", "-f", "segment", "-segment_time", "10", "-reset_timestamps", "1")
			if format != "mp4" {
				flags := "movflags=+frag_keyframe+empty_moov+default_base_moof"
				if format == "bframes-no-index" {
					flags += "+skip_trailer"
				}
				args = append(args, "-segment_format_options", flags)
			}
			cmd := exec.CommandContext(t.Context(), "ffmpeg", append(args, prefix+"%06d.mp4")...)
			cmd.Dir, cmd.Env = dir, recordEnv()
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			first, second := prefix+"000000.mp4", prefix+"000001.mp4"
			stamp := func(name string, sec int) {
				at := start.Add(time.Duration(sec) * time.Second)
				if err := os.Chtimes(filepath.Join(dir, name), at, at); err != nil {
					t.Fatal(err)
				}
			}
			stamp(first, 10)
			stamp(second, 25)
			if _, _, ok := r.EventRecording("test", start.Add(21*time.Second)); ok {
				t.Error("late seal extended video beyond the last frame")
			}
			stamp(second, 20)
			last, err := os.Stat(filepath.Join(dir, second))
			if err != nil {
				t.Fatal(err)
			}
			if err := ApplyRetention(dir, 0, last.Size()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, first)); !os.IsNotExist(err) {
				t.Fatal("first segment was not removed")
			}
			decode := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-nostdin", "-xerror", "-i", filepath.Join(dir, second), "-vf", "scale=1:1,format=gray", "-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1")
			decode.Env = recordEnv()
			if frames, err := decode.Output(); err != nil || len(frames) != 40 {
				t.Fatalf("retained video frames=%d, err=%v", len(frames), err)
			}
			for _, sec := range []int{9, 10, 16, 20, 21} {
				name, offset, ok := r.EventRecording("test", start.Add(time.Duration(sec)*time.Second))
				want := sec >= 10 && sec < 20
				if ok != want || (ok && (name != second || offset != time.Duration(sec-10)*time.Second)) {
					t.Errorf("wrong mapping after retention at %ds: matched=%v offset=%v", sec, ok, offset)
				}
			}
			if err := os.Truncate(filepath.Join(dir, second), last.Size()-16); err != nil {
				t.Fatal(err)
			}
			stamp(second, 20)
			if _, _, ok := r.EventRecording("test", start.Add(16*time.Second)); ok {
				t.Fatal("matched a damaged recording")
			}
		})
	}
}

func TestEventRecordingIgnoresAudioTail(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires FFmpeg")
	}
	r, _, _ := testRecorder(t)
	dir, err := prepareDirectory(r.Config().Dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Truncate(time.Second).Add(-time.Minute)
	name := start.Format("20060102_150405") + "_ABCDEFGHIJKL_000000.mp4"
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-nostdin", "-f", "lavfi", "-i", "color=size=64x64:rate=4:duration=5",
		"-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=9", "-c:v", "libx264", "-c:a", "aac", "-movflags", "+faststart", name)
	cmd.Dir, cmd.Env = dir, recordEnv()
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := r.EventRecording("test", start.Add(4*time.Second)); !ok {
		t.Fatal("video missing")
	}
	if _, _, ok := r.EventRecording("test", start.Add(6*time.Second)); ok {
		t.Fatal("matched only an audio tail")
	}
}
