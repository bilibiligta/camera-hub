package record

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestScheduleHandoffPreservesPendingEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, a, admin := testRecorder(t)
		a.latency = time.Minute
		r.config.Audio = true
		if err := r.safety.SetAutomation(admin, true); err != nil {
			t.Fatal(err)
		}
		p, _ := r.Plan("test")
		p.EventWindowEnabled = true
		p.Audio = true
		r.SetPlan(p)
		now := time.Now()
		r.triggerWindow(t.Context(), "test", now)
		synctest.Wait()
		b := r.buffers["test"]
		if b == nil {
			t.Fatal("missing initial ring")
		}
		r.schedules["test"] = Schedule{Enabled: true, Continuous: true}
		r.reconcile(t.Context(), now)
		synctest.Wait()
		if !r.Status("test").EventPending || !r.Status("test").Starting {
			t.Fatal("schedule discarded the pending event or failed to start")
		}
		r.triggerWindow(t.Context(), "test", now.Add(time.Second))
		// 计划首帧之后的媒体只由定时录像负责。
		b.handoff = now.Add(2 * time.Second)
		var archived bool
		_, err := r.advanceWindow(b, now.Add(-150*time.Second), 0, 300*time.Second, func(from, to time.Duration) error {
			archived = from == 0 && to == 152*time.Second
			return nil
		})
		if err != nil || !archived || r.Status("test").EventPending {
			t.Fatal("event tail was lost or extended beyond handoff")
		}
		synctest.Wait()
		select {
		case <-b.done:
		default:
			t.Fatal("completed event kept the old buffer alive")
		}
		if !r.Status("test").Starting || r.Status("test").Buffering {
			t.Fatal("scheduled recording did not take over")
		}
	})
}

func TestEventArchiveAudio(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires ffmpeg")
	}
	for _, tc := range []struct{ name, seconds, audio, want string }{
		{"normal", "300", "300", ""},
		{"truncated", "6", "1", audioShort},
		{"missing", "6", "", audioMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=size=64x64:rate=20:duration=" + tc.seconds}
			if tc.audio != "" {
				args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=8000:duration="+tc.audio, "-c:a", "aac")
			}
			const file = "window.mp4"
			args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-threads", "1", "-movflags", "+faststart", filepath.Join(dir, file))
			cmd := exec.CommandContext(t.Context(), "ffmpeg", args...)
			cmd.Env = recordEnv()
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			if tc.name == "normal" {
				f, err := os.Open(filepath.Join(dir, file))
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				header, _ := io.ReadAll(io.LimitReader(f, 2<<20))
				t.Logf("moov=%d soun=%d mdat=%d", bytes.Index(header, []byte("moov")), bytes.Index(header, []byte("soun")), bytes.Index(header, []byte("mdat")))
			}
			if got := archiveAudioWarning(dir, file); got != tc.want {
				t.Fatalf("got %q, expected %q", got, tc.want)
			}
		})
	}
}

func TestPreRollAudioPlanRebuild(t *testing.T) {
	r, a, admin := testRecorder(t)
	a.latency = time.Minute
	r.config.Audio = true
	if err := r.safety.SetAutomation(admin, true); err != nil {
		t.Fatal(err)
	}
	p, _ := r.Plan("test")
	p.EventWindowEnabled = true
	if err := r.SavePlan(p, nil); err != nil {
		t.Fatal(err)
	}
	r.reconcile(t.Context(), time.Now())
	current := func() *eventBuffer { r.mu.Lock(); defer r.mu.Unlock(); return r.buffers["test"] }
	old := current()
	if old == nil || old.plan.Audio {
		t.Fatal("unexpected starting ring")
	}
	for _, audio := range []bool{true, false} {
		p.Audio = audio
		if err := r.SavePlan(p, nil); err != nil {
			t.Fatal(err)
		}
		next := current()
		if next == nil || next == old || next.plan.Audio != audio {
			t.Fatal("wrong audio snapshot after plan change")
		}
		select {
		case <-old.done:
		default:
			t.Fatal("old buffer still reading")
		}
		old = next
	}
}
