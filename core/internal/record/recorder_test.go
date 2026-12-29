package record

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

type testSource struct {
	protocol.Adapter
	device  model.Device
	source  string
	latency time.Duration
	err     error
}

func (a *testSource) Device() *model.Device { return &a.device }
func (a *testSource) SourceURL(ctx context.Context) (string, error) {
	if a.latency > 0 {
		select {
		case <-time.After(a.latency):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return a.source, a.err
}

func testRecorder(t *testing.T) (*Recorder, *testSource, context.Context) {
	t.Helper()
	ctx := control.WithHumanSession(context.Background(), "test", model.RoleAdmin)
	state := control.NewSafetyState()
	if err := state.SetRecord(ctx, true); err != nil {
		t.Fatal(err)
	}
	adapter := &testSource{device: model.Device{ID: "test", Enabled: true, Capabilities: model.Capabilities{Record: true}}}
	r := NewRecorder(nil, state, model.RecordConfig{Dir: t.TempDir(), Days: 7, MaxGB: 1, SegmentSeconds: 1})
	r.SetLookup(func(id string) protocol.Adapter {
		if id == "test" {
			return adapter
		}
		return nil
	})
	r.SetPlan(model.RecordingPlan{DeviceID: "test", Enabled: true})
	t.Cleanup(r.ForceStopAll)
	return r, adapter, ctx
}

func TestRecorderGates(t *testing.T) {
	r, a, ctx := testRecorder(t)
	if err := r.Start(context.Background(), "test", RecordOptions{}); !errors.Is(err, model.ErrUnauthorized) {
		t.Fatal(err)
	}
	if err := r.safety.SetRecord(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := r.StartInternal(ctx, "test", RecordOptions{}); !errors.Is(err, model.ErrDisabled) {
		t.Fatal(err)
	}
	if err := r.safety.SetRecord(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(ctx, "test", RecordOptions{Audio: true}); !errors.Is(err, model.ErrDisabled) {
		t.Fatal(err)
	}
	a.device.Enabled = false
	if err := r.Start(ctx, "test", RecordOptions{}); !errors.Is(err, model.ErrDisabled) {
		t.Fatal(err)
	}
	a.device.Enabled = true
	a.err = errors.New("PRIVATE_SOURCE")
	if err := r.Start(ctx, "test", RecordOptions{}); err == nil || strings.Contains(err.Error(), "PRIVATE_SOURCE") || strings.Contains(r.Status("test").Failure, "PRIVATE_SOURCE") {
		t.Fatalf("错误未脱敏")
	}
	r.SetPlan(model.RecordingPlan{DeviceID: "test", Enabled: false})
	if err := r.Start(ctx, "test", RecordOptions{}); !errors.Is(err, model.ErrDisabled) {
		t.Fatal(err)
	}
}

func TestSchedule(t *testing.T) {
	s := Schedule{Enabled: true, Days: []int{1}, Start: "22:10", End: "02:00"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	monday := time.Date(2026, 12, 21, 22, 10, 0, 0, time.UTC)
	for _, tc := range []struct {
		offset time.Duration
		active bool
	}{{-time.Minute, false}, {0, true}, {3 * time.Hour, true}, {3*time.Hour + 50*time.Minute, false}, {24 * time.Hour, false}} {
		if got := s.active(monday.Add(tc.offset)); got != tc.active {
			t.Errorf("%s active=%t", tc.offset, got)
		}
	}
	if !s.endOfWindow(monday).Equal(monday.Add(3*time.Hour + 50*time.Minute)) {
		t.Error("跨日结束时间错误")
	}
	s.Start, s.End = "00:00", "00:00"
	if !s.active(monday) || s.active(monday.Add(2*time.Hour)) {
		t.Error("全天计划匹配错误")
	}
	s.Days = []int{1, 1}
	if s.Validate() == nil {
		t.Error("星期重复应报错")
	}
	s.Days = []int{7}
	if s.Validate() == nil {
		t.Error("星期越界应报错")
	}
	s.Days = []int{1}
	s.End = "25:00"
	if s.Validate() == nil {
		t.Error("结束时间无效应报错")
	}
}

func TestPlanPersistence(t *testing.T) {
	r, _, _ := testRecorder(t)
	f := filepath.Join(t.TempDir(), "settings.json")
	if err := r.LoadPlans(f); err != nil {
		t.Fatal(err)
	}
	plan := model.RecordingPlan{DeviceID: "test", Enabled: true, MaxBytes: 1234, RetentionDays: 21}
	s := Schedule{Enabled: true, Days: []int{1, 2}, Start: "18:00", End: "19:30"}
	if err := r.SavePlan(plan, &s); err != nil {
		t.Fatal(err)
	}
	s.Days[0] = 6
	if r.Schedule("test").Days[0] != 1 {
		t.Error("计划应独立于调用者数据")
	}
	restored, _, _ := testRecorder(t)
	if err := restored.LoadPlans(f); err != nil {
		t.Fatal(err)
	}
	if v, ok := restored.Plan("test"); !ok || v != plan {
		t.Errorf("计划未恢复 %+v", v)
	}
	if v := restored.Schedule("test"); !v.Enabled || len(v.Days) != 2 || v.Days[0] != 1 || v.Start != "18:00" {
		t.Errorf("时段未恢复 %+v", v)
	}
	if err := restored.DeletePlan("test"); err != nil {
		t.Fatal(err)
	}
	fresh, _, _ := testRecorder(t)
	if err := fresh.LoadPlans(f); err != nil {
		t.Fatal(err)
	}
	if fresh.Schedule("test").Enabled {
		t.Error("已删除计划意外恢复")
	}
}

func TestRetentionAndAccess(t *testing.T) {
	r, _, _ := testRecorder(t)
	dir := r.Config().Dir
	sub, err := prepareDirectory(dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", ".", "..", "../other", "a\\b", "a/b", "a:b"} {
		if _, err := prepareDirectory(dir, id); err == nil {
			t.Errorf("接受无效设备名 %q", id)
		}
	}
	old, newest, active := "20260101_010101.mp4", "20260102_010101.mp4", "20260103_010101_ABCD2345ABCD_000000.mp4"
	for i, n := range []string{old, newest, active, "notes.txt", "private.mp4"} {
		p := filepath.Join(sub, n)
		if err := os.WriteFile(p, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(time.Duration(i-5) * time.Hour)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(sub, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "nested", old), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := ListRecordings(dir)
	if err != nil || len(list) != 3 || list[0].Name != active {
		t.Fatalf("列表异常 %+v %v", list, err)
	}
	if err := applyRetention(sub, 7, 4, func(name string) bool { return name == active }); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"notes.txt", "private.mp4", "nested/" + old, active} {
		if _, err := os.Stat(filepath.Join(sub, n)); err != nil {
			t.Errorf("不应删除 %s", n)
		}
	}
	if _, err := os.Stat(filepath.Join(sub, old)); !os.IsNotExist(err) {
		t.Error("过期文件未清理")
	}
	for _, n := range []string{"private.mp4", "notes.txt", "nested/" + old, "../" + old} {
		if err := r.DeleteRecording("test", n); !errors.Is(err, model.ErrNotFound) {
			t.Errorf("不应允许删除 %q", n)
		}
	}
	if err := r.DeleteRecording("test", active); err != nil {
		t.Fatal(err)
	}
}

func TestRecordingRejectsLinks(t *testing.T) {
	r, _, _ := testRecorder(t)
	dir := r.Config().Dir
	other := t.TempDir()
	name := "20260101_010101.mp4"
	if err := os.WriteFile(filepath.Join(other, name), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, "link")); err != nil {
		t.Skip("没有创建符号链接的权限")
	}
	if _, err := prepareDirectory(dir, "link"); err == nil {
		t.Fatal("允许写入外部目录")
	}
	if _, err := OpenRecording(dir, "link", name); err == nil {
		t.Fatal("允许打开外部文件")
	}
	if err := r.DeleteRecording("link", name); err == nil {
		t.Fatal("允许删除外部文件")
	}
	if err := ApplyRetention(filepath.Join(dir, "link"), 0, 1); err == nil {
		t.Fatal("不应跟随链接进行清理")
	}
}

// 以本机合成的 H.264 + AAC MPEG-TS 模拟连续视频输入，全程不访问真实设备。
func TestFFmpegCapture(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("未安装 ffmpeg")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("未安装 ffprobe")
	}
	source := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x120:rate=12", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "12", "-c:v", "libx264", "-preset", "ultrafast", "-g", "12", "-c:a", "aac", "-f", "mpegts", "pipe:1")
	data, err := source.Output()
	if err != nil {
		t.Fatalf("合成输入失败 %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		for i := 0; i < len(data); i += 188 * 32 {
			if _, err := w.Write(data[i:min(i+188*32, len(data))]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-req.Context().Done():
				return
			case <-time.After(25 * time.Millisecond):
			}
		}
	}))
	defer srv.Close()
	r, a, ctx := testRecorder(t)
	a.source = srv.URL + "/stream.ts"
	defer r.ForceStopAll()
	if err := r.Start(ctx, "test", RecordOptions{}); err != nil {
		t.Fatal(err)
	}
	if !r.IsRecording("test") {
		t.Fatal("有首帧后未报告录制状态")
	}
	if err := r.Start(ctx, "test", RecordOptions{}); !errors.Is(err, model.ErrConflict) {
		t.Errorf("重复开始应被拒绝 %v", err)
	}
	time.Sleep(350 * time.Millisecond)
	if err := r.Stop(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if r.IsRecording("test") {
		t.Fatal("录像进程未退出")
	}
	files, err := ListRecordings(r.Config().Dir)
	if err != nil || len(files) < 2 {
		t.Fatalf("未产生分片 %+v %v", files, err)
	}
	for _, f := range files {
		path := filepath.Join(r.Config().Dir, "test", f.Name)
		out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_type", "-of", "csv=p=0", path).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "video" {
			t.Fatalf("默认应仅含视频 %s %v", out, err)
		}
		if out, err := exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", path, "-f", "null", "-").CombinedOutput(); err != nil {
			t.Fatalf("分片解码失败 %s %v", out, err)
		}
	}
	t.Logf("已复核 %d 个仅含视频的 MP4 分片", len(files))
}

func TestFFmpegEarlyExit(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("未安装 ffmpeg")
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	r, a, ctx := testRecorder(t)
	a.source = srv.URL + "/private"
	if err := r.Start(ctx, "test", RecordOptions{}); !errors.Is(err, errNoVideoFrame) || r.Status("test").Failure != errNoVideoFrame.Error() || strings.Contains(err.Error(), "private") {
		t.Errorf("错误未处理或泄漏源地址 %v", err)
	}
	if r.IsRecording("test") {
		t.Error("启动失败后不应处于录制状态")
	}
}

func TestRecordSourceKeepsAuthOutOfFFmpeg(t *testing.T) {
	source := "rtsp://test.invalid/stream?example=fixture"
	if _, err := recordSource(context.Background(), nil, "camera", source); err == nil {
		t.Fatal("没有内存中继服务时不能把含参数源交给子进程")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "PATCH" || req.URL.Query().Get("name") != "camera" || req.URL.Query().Get("src") != source {
			t.Error("应调用仅内存流注册")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	relay := &protocol.Go2RTCClient{BaseURL: server.URL, HTTP: server.Client(), MemoryOnly: true}
	out, err := recordSource(context.Background(), relay, "camera", source)
	if err != nil || out != "rtsp://127.0.0.1:8554/camera" {
		t.Fatalf("录像中继地址异常 %v", err)
	}
}

func TestRetentionUsesCurrentSettingsAndProtectsActiveFile(t *testing.T) {
	r, _, _ := testRecorder(t)
	old := r.Config().Dir
	current := t.TempDir()
	name := "20260101_010101.mp4"
	activePrefix := "20260101_010101_ABCD2345ABCD_"
	latest := activePrefix + "000001.mp4"
	for _, dir := range []string{old, current} {
		path, err := prepareDirectory(dir, "test")
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{name, activePrefix + "000000.mp4", latest} {
			f := filepath.Join(path, n)
			if err := os.WriteFile(f, []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
			ts := time.Now().AddDate(0, 0, -2)
			if err := os.Chtimes(f, ts, ts); err != nil {
				t.Fatal(err)
			}
		}
	}
	r.UpdateSettings(current, 1, 1)
	r.active["test"] = &recording{prefix: activePrefix}
	defer delete(r.active, "test")
	if !errors.Is(r.DeleteRecording("test", latest), model.ErrConflict) {
		t.Fatal("不得删除活动分片")
	}
	r.cleanup()
	for _, f := range []string{filepath.Join(old, "test", name), filepath.Join(current, "test", latest)} {
		if _, err := os.Stat(f); err != nil {
			t.Error("旧配置目录及活动录像都不应被清理")
		}
	}
	for _, n := range []string{name, activePrefix + "000000.mp4"} {
		if _, err := os.Stat(filepath.Join(current, "test", n)); !os.IsNotExist(err) {
			t.Error("新目录中的历史分片未按新保留天数清理")
		}
	}
}

func TestRecordingModeSwitches(t *testing.T) {
	r, _, ctx := testRecorder(t)
	if err := r.safety.SetAutomation(ctx, true); err != nil {
		t.Fatal(err)
	}
	plan, _ := r.Plan("test")
	all := Schedule{Enabled: true, Days: []int{0, 1, 2, 3, 4, 5, 6}, Start: "00:00", End: "00:00"}
	for _, tc := range []struct{ scheduled, events bool }{{true, false}, {false, true}, {false, false}, {true, true}} {
		plan.DisableEvents = !tc.events
		all.Enabled = tc.scheduled
		if err := r.SavePlan(plan, &all); err != nil {
			t.Fatal(err)
		}
		for day := 0; day < 7; day++ {
			now := time.Date(2026, 1, 4+day, 0, 0, 0, 0, time.UTC)
			if r.allowedLocked("test", "motion", now) != (tc.events && !tc.scheduled) || r.allowedLocked("test", "schedule", now) != tc.scheduled || !r.allowedLocked("test", "manual", now) {
				t.Fatal("wrong recording trigger", tc, day)
			}
		}
	}
	plan.Audio = true
	if err := r.SavePlan(plan, nil); err == nil {
		t.Fatal("recording audio should require global consent")
	}
	r.config.Audio = true
	if err := r.SavePlan(plan, nil); err != nil {
		t.Fatal(err)
	}
}

func TestContinuousKeepsWindowAndRevokedAudio(t *testing.T) {
	r, _, _ := testRecorder(t)
	r.config.Audio = true
	path := filepath.Join(t.TempDir(), "plans")
	if err := r.LoadPlans(path); err != nil {
		t.Fatal(err)
	}
	p, _ := r.Plan("test")
	p.Audio = true
	s := Schedule{Enabled: true, Continuous: true, Days: []int{1}, Start: "08:00", End: "09:00"}
	if err := r.SavePlan(p, &s); err != nil {
		t.Fatal(err)
	}
	other, _, _ := testRecorder(t)
	if err := other.LoadPlans(path); err != nil {
		t.Fatal(err)
	}
	p, _ = other.Plan("test")
	s = other.Schedule("test")
	now := time.Date(2026, 1, 4, 23, 30, 0, 0, time.UTC)
	if p.Audio || !s.active(now) || s.endOfWindow(now) != now.Add(30*time.Minute) {
		t.Fatal(p, s)
	}
	s.Continuous = false
	if s.active(now) || !s.active(now.Add(9*time.Hour)) {
		t.Fatal(s)
	}
	if err := other.SavePlan(p, &s); err != nil {
		t.Fatal(err)
	}
}
