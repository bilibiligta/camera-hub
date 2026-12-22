package record

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

func TestVideoProgressRequiresNewFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rd, wr := io.Pipe()
		defer rd.Close()
		defer wr.Close()
		var ready, stalled atomic.Int32
		go watchVideoProgress(rd, func() { ready.Add(1) }, func() { stalled.Add(1) })
		send := func(data string) {
			t.Helper()
			if _, err := io.WriteString(wr, data); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		send("frame=0\nframe=invalid\nout_time_ms=500000\n")
		if ready.Load() != 0 {
			t.Fatal("audio or malformed data started a video recording")
		}
		send("frame= 1\n")
		time.Sleep(recordVideoTimeout - time.Second)
		send("frame= 2\n")
		time.Sleep(recordVideoTimeout - time.Second)
		send("frame= 2\nout_time_ms=6000000\nprogress=continue\nframe=1\n")
		if ready.Load() != 1 || stalled.Load() != 0 {
			t.Fatal("positive frame counts must keep one recording alive")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if stalled.Load() != 1 {
			t.Fatal("audio kept the stalled recording alive")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		var stalled atomic.Bool
		watchVideoProgress(strings.NewReader("frame=4\nprogress=end\n"), func() {}, func() { stalled.Store(true) })
		time.Sleep(recordVideoTimeout)
		synctest.Wait()
		if stalled.Load() {
			t.Fatal("a completed recording retained its watchdog")
		}
	})
}

type slowRecordSource struct{ *testSource }

func (a *slowRecordSource) SourceURL(ctx context.Context) (string, error) {
	<-ctx.Done()
	// 即使源在超时后返回成功，也不得开始写入。
	return "rtsp://127.0.0.1:1/test", nil
}

func TestSlowRecordingSourceTimeoutAndStop(t *testing.T) {
	for _, manual := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r, a, ctx := testRecorder(t)
			slow := &slowRecordSource{a}
			r.SetLookup(func(string) protocol.Adapter { return slow })
			done := make(chan error, 1)
			go func() { done <- r.Start(ctx, "test", RecordOptions{}) }()
			time.Sleep(13 * time.Second)
			synctest.Wait()
			if status := r.Status("test"); !status.Starting || status.Active {
				t.Fatal("slow startup must remain pending until a real frame arrives")
			}
			if manual {
				r.StopInternal("test")
			}
			err := <-done
			status := r.Status("test")
			if status.Active || status.Starting {
				t.Fatal("late source was not retired")
			}
			if manual {
				if !errors.Is(err, model.ErrDisabled) || status.Failure != "" {
					t.Fatal("operator stop was reported as a device failure")
				}
			} else if !errors.Is(err, errFirstFrameTimeout) || status.Failure != errFirstFrameTimeout.Error() {
				t.Fatal("startup timeout was not reflected in status")
			}
			if entries, err := os.ReadDir(r.Config().Dir); err != nil || len(entries) > 0 {
				t.Fatal("expired source created recording files")
			}
		})
	}
}

func TestRecordRTSPSelectsAllowedTracks(t *testing.T) {
	for _, audio := range []bool{false, true} {
		args, err := recordArgs("rtsp://127.0.0.1:8554/cam", "synthetic_", 5, audio)
		if err != nil {
			t.Fatal(err)
		}
		line := strings.Join(args, " ")
		if !strings.Contains(line, "-map 0:v:0 -c:v copy") || !strings.Contains(line, "-timeout 15000000") {
			t.Fatal("video must remain mandatory and avoid re-encoding")
		}
		if audio && (!strings.Contains(line, "-allowed_media_types video+audio ") || !strings.Contains(line, "-map 0:a:0? -c:a aac")) {
			t.Fatal("recording audio must tolerate a missing track")
		}
		if !audio && (!strings.Contains(line, "-allowed_media_types video ") || !strings.Contains(line, " -an ") || strings.Contains(line, "0:a:")) {
			t.Fatal("silent recording requested audio")
		}
	}
}
