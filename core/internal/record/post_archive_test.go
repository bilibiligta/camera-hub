package record

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPostOnlyKeyframeMedia(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires ffmpeg")
	}
	for _, seconds := range []int{120, 1799, 1800, 3610, 1815} {
		t.Run(strconv.Itoa(seconds), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			audio := seconds == 1815
			args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=64x64:rate=1:duration=" + strconv.Itoa(seconds)}
			if audio {
				// Group AAC packets into delayed PES bursts. A short interleave
				// queue incorrectly places part of the first clip's audio in the tail.
				args = append(args, "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d="+strconv.Itoa(seconds), "-c:a", "aac", "-muxdelay", "10")
			}
			args = append(args, "-t", strconv.Itoa(seconds), "-c:v", "libx264", "-preset", "ultrafast", "-g", "7")
			if seconds == 1799 {
				args = append(args, "-bf", "2")
			}
			args = append(args, "-f", "mpegts", "pipe:1")
			source := exec.CommandContext(ctx, "ffmpeg", args...)
			source.Env = recordEnv()
			data, err := source.Output()
			if err != nil {
				t.Fatal("cannot create test stream")
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "video/mp2t")
				_, _ = w.Write(data)
			}))
			defer server.Close()
			r, a, admin := testRecorder(t)
			if err := r.safety.SetAutomation(admin, true); err != nil {
				t.Fatal(err)
			}
			a.source = server.URL
			r.config.Audio = audio
			plan, _ := r.Plan("test")
			plan.Audio = audio
			plan.SegmentMinutes = 60
			r.SetPlan(plan)
			_ = r.StartInternal(ctx, "test", RecordOptions{Duration: time.Hour})
			r.mu.Lock()
			item := r.active["test"]
			r.mu.Unlock()
			if item != nil {
				select {
				case <-item.done:
				case <-ctx.Done():
					t.Fatal("did not seal")
				}
			}
			files, err := ListRecordings(r.Config().Dir)
			if err != nil || len(files) == 0 {
				t.Fatalf("no files: %v, %s", err, r.Status("test").Failure)
			}
			var lengths []int
			total := 0
			for _, file := range files {
				path := filepath.Join(r.Config().Dir, file.DeviceID, file.Name)
				cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-i", path, "-vf", "scale=1:1,format=gray", "-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1")
				cmd.Env = recordEnv()
				frames, err := cmd.Output()
				if err != nil || len(frames) > 1800 || len(frames) == 0 {
					t.Fatalf("invalid clip: %v, frames=%d", err, len(frames))
				}
				total += len(frames)
				if audio {
					sound := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-i", path, "-map", "0:a:0", "-ar", "1000", "-ac", "1", "-f", "u8", "pipe:1")
					sound.Env = recordEnv()
					pcm, err := sound.Output()
					if err != nil || len(pcm) > 1800000 || len(pcm) < len(frames)*1000-1000 || len(pcm) > len(frames)*1000+1000 {
						t.Fatalf("audio=%dms video=%ds: %v", len(pcm), len(frames), err)
					}
				}
				lengths = append(lengths, len(frames))
			}
			slices.Sort(lengths)
			if total != seconds || len(files) != (seconds+1799)/1800 {
				t.Fatalf("unexpected split: %v", lengths)
			}
			t.Log(lengths)
		})
	}
}

func TestPostOnlyProtectParts(t *testing.T) {
	dir := t.TempDir()
	p, err := newPostArchive(dir)
	if err != nil {
		t.Fatal(err)
	}
	file := "part000000000.mp4"
	if err := os.WriteFile(filepath.Join(p.tmp, file), []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	if p.collect(strings.NewReader(file+",0,1806\n")) == nil || p.close() == nil {
		t.Fatal("invalid oversized part accepted")
	}
	ageEventDir(t, p.tmp)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if removeEventDir(root, filepath.Base(p.tmp), time.Now(), nil) {
		t.Fatal("deleted unsealed event")
	}
	if b, err := os.ReadFile(filepath.Join(p.tmp, file)); err != nil || !bytes.Equal(b, []byte("synthetic")) {
		t.Fatal("lost source")
	}
}

func TestPostOnlyFailedMergeRetainsSealedParts(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no remuxer available
	dir := t.TempDir()
	p, err := newPostArchive(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"part000000000.mp4", "part000000001.mp4"} {
		if err := os.WriteFile(filepath.Join(p.tmp, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.collect(strings.NewReader("part000000000.mp4,0,301\npart000000001.mp4,301,602\n")); err != nil {
		t.Fatal(err)
	}
	if p.close() == nil {
		t.Fatal("missing remuxer was not reported")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 {
		t.Fatal("sealed parts not retained")
	}
	for i, file := range files {
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil || string(data) != "part00000000"+strconv.Itoa(i)+".mp4" {
			t.Fatal("lost or repeated a sealed part")
		}
	}
}
