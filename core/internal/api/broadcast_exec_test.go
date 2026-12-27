package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
)

// execFakeAdapter 是可观测的假对讲适配器：只记录建链/断链、帧大小与到达时间，不触达任何真实设备。
type execFakeAdapter struct {
	device *model.Device

	opens  atomic.Int32
	ends   atomic.Int32
	frames atomic.Int32

	firstOnce  sync.Once
	firstFrame chan struct{}

	mu         sync.Mutex
	frameTimes []time.Time
	frameSizes []int
	mode       any
	talkErr    error
	writeErr   error
	openBlock  time.Duration
	writeGate  chan struct{}
}

var _ protocol.Adapter = (*execFakeAdapter)(nil)
var _ protocol.TalkAudioWriter = (*execFakeAdapter)(nil)

func newExecFakeAdapter(id string) *execFakeAdapter {
	return &execFakeAdapter{device: &model.Device{
		ID:           id,
		Name:         "测试音箱 " + id,
		Enabled:      true,
		Capabilities: model.Capabilities{Talk: true},
	}}
}

func (a *execFakeAdapter) Device() *model.Device { return a.device }

func (a *execFakeAdapter) StreamURL(context.Context) (string, error) {
	return "", model.ErrUnsupported
}

func (a *execFakeAdapter) PTZ(context.Context, model.PTZCommand) error {
	return model.ErrUnsupported
}

func (a *execFakeAdapter) Audio(context.Context, bool) error { return model.ErrUnsupported }

func (a *execFakeAdapter) Events(context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}

func (a *execFakeAdapter) Talk(ctx context.Context, on bool) error {
	if !on {
		a.ends.Add(1)
		return nil
	}
	a.opens.Add(1)
	a.mu.Lock()
	a.mode = ctx.Value(model.TalkModeKey{})
	block, err := a.openBlock, a.talkErr
	a.mu.Unlock()
	if block > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(block):
		}
	}
	return err
}

func (a *execFakeAdapter) WriteTalkAudio(ctx context.Context, alaw []byte) error {
	a.mu.Lock()
	writeErr, gate, first := a.writeErr, a.writeGate, a.firstFrame
	a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if first != nil {
		a.firstOnce.Do(func() { close(first) })
	}
	// 测试用闸门：让帧停在写入中间，便于观察任务处于 running 或模拟超时。
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if writeErr != nil {
		return writeErr
	}
	now := time.Now()
	a.mu.Lock()
	a.frameTimes = append(a.frameTimes, now)
	a.frameSizes = append(a.frameSizes, len(alaw))
	a.mu.Unlock()
	a.frames.Add(1)
	return nil
}

func (a *execFakeAdapter) sizes() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]int(nil), a.frameSizes...)
}

func (a *execFakeAdapter) times() []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]time.Time(nil), a.frameTimes...)
}

// execAttachAdapter 把假适配器挂到测试 Hub 上：设备启用且声明支持对讲。
func execAttachAdapter(t *testing.T, s *Server, a *execFakeAdapter) {
	t.Helper()
	hub := s.hub
	hub.mu.Lock()
	defer hub.mu.Unlock()
	hub.devices[a.device.ID] = a.device
	hub.adapters[a.device.ID] = a
}

// newScheduledExecTask 直接写入任务存储，构造一条已排期的定时广播任务（跳过 HTTP 的「不得排在过去」校验）。
func newScheduledExecTask(t *testing.T, s *Server, name string, deviceIDs []string, at time.Time, mutate func(*broadcastTask)) broadcastTask {
	t.Helper()
	task := broadcastTask{
		Name:        name,
		Status:      "scheduled",
		ScheduledAt: at.UTC().Format(time.RFC3339),
		DeviceIDs:   deviceIDs,
		Text:        "服务端定时广播测试",
		Voice:       "cmn",
	}
	if mutate != nil {
		mutate(&task)
	}
	created, err := s.broadcastTasks.create(task)
	if err != nil {
		t.Fatalf("创建定时广播任务失败: %v", err)
	}
	if created.ID == "" || created.Status != "scheduled" {
		t.Fatalf("任务未被记录为 scheduled：%+v", created)
	}
	return created
}

func execTaskByID(t *testing.T, s *Server, id string) broadcastTask {
	t.Helper()
	tasks, err := s.broadcastTasks.list(0)
	if err != nil {
		t.Fatalf("读取广播任务失败: %v", err)
	}
	for _, task := range tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("广播任务 %s 不存在", id)
	return broadcastTask{}
}

func execOpts(alaw []byte, interval time.Duration) broadcastExecOptions {
	return broadcastExecOptions{DecodedALaw: alaw, FrameInterval: interval}
}

func TestBroadcastDataDirFollowsRecordingParent(t *testing.T) {
	tmp := t.TempDir()
	recordDir := filepath.Join(tmp, "data", "recordings")
	want := filepath.Join(tmp, "data", "broadcast-media")

	// 录像目录的父目录优先：即使 settings.json 在别处，也放到录像目录的父目录下。
	cfg := model.DefaultConfig()
	cfg.Record.Dir = recordDir
	cfg.SettingsFile = filepath.Join(tmp, "elsewhere", "settings.json")
	if got := broadcastDataDir(cfg); got != want {
		t.Fatalf("广播媒体目录应取录像目录父目录：got %q want %q", got, want)
	}

	// 录像目录为空时回退到 settings.json 同级。
	cfg = model.DefaultConfig()
	cfg.Record.Dir = ""
	cfg.SettingsFile = filepath.Join(tmp, "fallback", "settings.json")
	if got := broadcastDataDir(cfg); got != filepath.Join(tmp, "fallback", "broadcast-media") {
		t.Fatalf("录像目录为空时应回退到 settings.json 同级：got %q", got)
	}

	// 未展开的占位路径不算有效录像目录，同样回退。
	cfg = model.DefaultConfig()
	cfg.Record.Dir = "<recordings>"
	cfg.SettingsFile = filepath.Join(tmp, "placeholder", "settings.json")
	if got := broadcastDataDir(cfg); got != filepath.Join(tmp, "placeholder", "broadcast-media") {
		t.Fatalf("占位录像目录应回退到 settings.json 同级：got %q", got)
	}

	// 默认配置 /data/recordings → 父目录下的 broadcast-media，而不是放进 recordings 内部。
	def := model.DefaultConfig()
	wantDefault := filepath.Join(filepath.Dir(filepath.Clean(def.Record.Dir)), "broadcast-media")
	if got := broadcastDataDir(def); got != wantDefault {
		t.Fatalf("默认录像目录应推导到父目录：got %q want %q", got, wantDefault)
	}
	if got := broadcastDataDir(def); got == filepath.Join(filepath.Clean(def.Record.Dir), "broadcast-media") {
		t.Fatalf("广播媒体目录不得落在录像目录内部：%q", got)
	}

	// 测试服务器实际使用的目录与录像目录一致地推导到独立子目录。
	server, _, _ := newTestServer(t)
	wantServer := filepath.Join(filepath.Dir(filepath.Clean(server.hub.config.Record.Dir)), "broadcast-media")
	if server.broadcastMedia.dir != wantServer {
		t.Fatalf("Server 的广播媒体目录推导不一致：got %q want %q", server.broadcastMedia.dir, wantServer)
	}
}

// 状态推进：scheduled →（扫描认领）running →（播送结束）done，并在真实运行中可观察到 running。
func TestScheduledBroadcastStateProgression(t *testing.T) {
	server, _, _ := newTestServer(t)
	adapter := newExecFakeAdapter("cam_exec_state")
	adapter.firstFrame = make(chan struct{})
	gate := make(chan struct{})
	adapter.writeGate = gate
	execAttachAdapter(t, server, adapter)

	task := newScheduledExecTask(t, server, "状态推进", []string{adapter.device.ID}, time.Now().Add(-time.Second), nil)
	if got := execTaskByID(t, server, task.ID); got.Status != "scheduled" {
		t.Fatalf("扫描前任务应为 scheduled：%q", got.Status)
	}

	finished := make(chan struct{})
	go func() {
		server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, 3*broadcastExecFrameBytes), 5*time.Millisecond), time.Now())
		close(finished)
	}()

	select {
	case <-adapter.firstFrame:
	case <-time.After(3 * time.Second):
		t.Fatal("等待首帧超时：执行器没有开始播送")
	}
	running := execTaskByID(t, server, task.ID)
	if running.Status != "running" {
		t.Fatalf("播送进行中任务应为 running：%q", running.Status)
	}
	if running.StartedAt == "" || running.EndedAt != "" {
		t.Fatalf("running 任务应已写 StartedAt 且未写 EndedAt：%+v", running)
	}

	close(gate)
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("等待执行器结束超时")
	}

	final := execTaskByID(t, server, task.ID)
	if final.Status != "done" {
		t.Fatalf("播送完成的任务应为 done：%q（error=%q）", final.Status, final.Error)
	}
	if final.OkDevices != 1 || final.FailedDevices != 0 || final.TotalDevices != 1 {
		t.Fatalf("done 任务计数不符：%+v", final)
	}
	if final.Error != "" {
		t.Fatalf("全部成功时不应有 Error：%q", final.Error)
	}
	if final.StartedAt == "" || final.EndedAt == "" {
		t.Fatalf("终态任务应记录 StartedAt 与 EndedAt：%+v", final)
	}
	if adapter.opens.Load() != 1 || adapter.ends.Load() != 1 {
		t.Fatalf("应恰好建链一次并断链一次：opens=%d ends=%d", adapter.opens.Load(), adapter.ends.Load())
	}
	if adapter.frames.Load() != 3 {
		t.Fatalf("应发送 3 帧，实际 %d 帧", adapter.frames.Load())
	}
}

// 发送节奏：160 字节一帧，按间隔匀速发送，不突发灌包。
func TestScheduledBroadcastPacing(t *testing.T) {
	server, _, _ := newTestServer(t)
	adapter := newExecFakeAdapter("cam_exec_pace")
	execAttachAdapter(t, server, adapter)

	interval := 10 * time.Millisecond
	const frameCount = 4
	task := newScheduledExecTask(t, server, "发送节奏", []string{adapter.device.ID}, time.Now().Add(-time.Second), nil)
	start := time.Now()
	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, frameCount*broadcastExecFrameBytes), interval), time.Now())
	elapsed := time.Since(start)

	final := execTaskByID(t, server, task.ID)
	if final.Status != "done" || final.OkDevices != 1 {
		t.Fatalf("任务应成功：%+v", final)
	}
	sizes := adapter.sizes()
	times := adapter.times()
	if len(sizes) != frameCount {
		t.Fatalf("应发送 %d 帧，实际 %d 帧", frameCount, len(sizes))
	}
	if broadcastExecFrameBytes != 160 {
		t.Fatalf("每帧字节数应为 160，常量实际为 %d", broadcastExecFrameBytes)
	}
	for i, size := range sizes {
		if size != 160 {
			t.Fatalf("第 %d 帧应为 160 字节，实际 %d", i+1, size)
		}
	}
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if gap < interval*3/4 {
			t.Fatalf("第 %d、%d 帧间隔 %v 小于节奏下限 %v：出现突发灌包", i, i+1, gap, interval*3/4)
		}
	}
	// 4 帧至少需要约 4 个间隔；若一次性灌完 elapsed 会接近 0。
	if elapsed < time.Duration(frameCount)*interval*3/4 {
		t.Fatalf("播送总耗时 %v 过短，未按 20ms/帧的节奏发送", elapsed)
	}
}

// 安全态拦截：一键安全停后整任务 failed、不建链、不发任何一帧。
func TestScheduledBroadcastSafetyBlocked(t *testing.T) {
	server, _, _ := newTestServer(t)
	adapter := newExecFakeAdapter("cam_exec_safety")
	execAttachAdapter(t, server, adapter)

	task := newScheduledExecTask(t, server, "安全态拦截", []string{adapter.device.ID}, time.Now().Add(-time.Second), nil)
	server.hub.SafetyStop()

	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, 2*broadcastExecFrameBytes), time.Millisecond), time.Now())

	final := execTaskByID(t, server, task.ID)
	if final.Status != "failed" {
		t.Fatalf("安全态停用后任务应为 failed：%q", final.Status)
	}
	if final.OkDevices != 0 || final.FailedDevices != 1 {
		t.Fatalf("安全态拦截的任务计数不符：%+v", final)
	}
	if final.Error != broadcastExecErrSafety {
		t.Fatalf("安全态拦截文案不符：%q", final.Error)
	}
	if adapter.opens.Load() != 0 || adapter.frames.Load() != 0 {
		t.Fatalf("安全态停用后不得建链或发送：opens=%d frames=%d", adapter.opens.Load(), adapter.frames.Load())
	}
	if final.StartedAt == "" || final.EndedAt == "" {
		t.Fatalf("失败任务也应记录 StartedAt/EndedAt：%+v", final)
	}
}

// 人工会话正在对讲/广播时：ControlLock 被人工会话持有，定时任务逐设备尝试都会因占用被跳过并计失败，
// 绝不抢占、不排队、不释放人工会话的锁。注意 ControlLock 是全局单一控制权锁：占用期间定时任务
// 即使换了设备也拿不到控制权，因此整任务 failed，原因逐设备计为「设备被人工会话占用，已跳过×N」。
func TestScheduledBroadcastSkippedWhileHumanSessionActive(t *testing.T) {
	server, _, _ := newTestServer(t)
	free := newExecFakeAdapter("cam_exec_free")
	busy := newExecFakeAdapter("cam_exec_busy")
	execAttachAdapter(t, server, free)
	execAttachAdapter(t, server, busy)

	humanCtx := control.WithHumanSessionValue(context.Background(), control.HumanSession{
		UserID:    "admin",
		Role:      model.RoleAdmin,
		SessionID: "exec-test-occupant",
		IssuedAt:  time.Now(),
	})
	if err := server.hub.Talk().StartBroadcast(humanCtx, busy.device.ID); err != nil {
		t.Fatalf("人工会话占用设备失败: %v", err)
	}
	t.Cleanup(func() { _ = server.hub.Talk().Stop(humanCtx, busy.device.ID) })
	humanOpens := busy.opens.Load()
	if humanOpens != 1 {
		t.Fatalf("人工会话应先建链一次：opens=%d", humanOpens)
	}

	task := newScheduledExecTask(t, server, "占用跳过", []string{busy.device.ID, free.device.ID}, time.Now().Add(-time.Second), nil)
	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, 2*broadcastExecFrameBytes), 2*time.Millisecond), time.Now())

	final := execTaskByID(t, server, task.ID)
	if final.Status != "failed" {
		t.Fatalf("人工会话占用控制权期间任务应为 failed：%q（error=%q）", final.Status, final.Error)
	}
	if final.OkDevices != 0 || final.FailedDevices != 2 {
		t.Fatalf("被占用跳过的设备计数不符：%+v", final)
	}
	want := "全部设备播送失败：设备被人工会话占用，已跳过×2"
	if final.Error != want {
		t.Fatalf("占用跳过文案不符：got %q want %q", final.Error, want)
	}
	if busy.opens.Load() != humanOpens || busy.frames.Load() != 0 || free.opens.Load() != 0 || free.frames.Load() != 0 {
		t.Fatalf("人工会话占用期间定时任务不得打开任何设备：busy(opens=%d frames=%d) free(opens=%d frames=%d)",
			busy.opens.Load(), busy.frames.Load(), free.opens.Load(), free.frames.Load())
	}
	// 人工会话的锁不得被定时任务释放或改写。
	if err := server.hub.Talk().WriteAudio(humanCtx, busy.device.ID, bytes.Repeat([]byte{0xD5}, broadcastExecFrameBytes)); err != nil {
		t.Fatalf("定时广播不应影响人工会话：%v", err)
	}
	// 人工会话结束后控制权释放，下一轮到点任务才能正常播送。
	if err := server.hub.Talk().Stop(humanCtx, busy.device.ID); err != nil {
		t.Fatalf("停止人工会话失败: %v", err)
	}
	next := newScheduledExecTask(t, server, "占用解除后", []string{free.device.ID}, time.Now().Add(-time.Second), nil)
	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, 2*broadcastExecFrameBytes), 2*time.Millisecond), time.Now())
	got := execTaskByID(t, server, next.ID)
	if got.Status != "done" || got.OkDevices != 1 || got.Error != "" {
		t.Fatalf("人工会话结束后任务应恢复正常：%+v", got)
	}
	if free.opens.Load() != 1 || free.frames.Load() != 2 || free.ends.Load() != 1 {
		t.Fatalf("空闲设备应完整播送 2 帧并释放链路：opens=%d frames=%d ends=%d", free.opens.Load(), free.frames.Load(), free.ends.Load())
	}
}

// 设备级部分失败：一台成功、一台因设备不存在失败，任务仍以 done 结束并在 Error 写明「1 台失败」。
func TestScheduledBroadcastPartialFailureEndsDone(t *testing.T) {
	server, _, _ := newTestServer(t)
	free := newExecFakeAdapter("cam_exec_partial_ok")
	execAttachAdapter(t, server, free)

	task := newScheduledExecTask(t, server, "部分失败", []string{"cam_exec_partial_missing", free.device.ID}, time.Now().Add(-time.Second), nil)
	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, 2*broadcastExecFrameBytes), 2*time.Millisecond), time.Now())

	final := execTaskByID(t, server, task.ID)
	if final.Status != "done" {
		t.Fatalf("部分成功应为 done：%q（error=%q）", final.Status, final.Error)
	}
	if final.OkDevices != 1 || final.FailedDevices != 1 || final.TotalDevices != 2 {
		t.Fatalf("部分成功计数不符：%+v", final)
	}
	want := "1 台失败：设备不存在或已停用"
	if final.Error != want {
		t.Fatalf("部分失败文案不符：got %q want %q", final.Error, want)
	}
	if free.opens.Load() != 1 || free.frames.Load() != 2 || free.ends.Load() != 1 {
		t.Fatalf("可用设备应完整播送并释放链路：opens=%d frames=%d ends=%d", free.opens.Load(), free.frames.Load(), free.ends.Load())
	}
}

// 全部设备都被占用：scheduled → running → failed，Error 写明「全部设备播送失败」及原因。
func TestScheduledBroadcastAllDevicesFailed(t *testing.T) {
	server, _, _ := newTestServer(t)
	busy := newExecFakeAdapter("cam_exec_all_busy")
	execAttachAdapter(t, server, busy)

	humanCtx := control.WithHumanSessionValue(context.Background(), control.HumanSession{
		UserID:    "admin",
		Role:      model.RoleAdmin,
		SessionID: "exec-test-occupant-all",
		IssuedAt:  time.Now(),
	})
	if err := server.hub.Talk().StartBroadcast(humanCtx, busy.device.ID); err != nil {
		t.Fatalf("人工会话占用设备失败: %v", err)
	}
	t.Cleanup(func() { _ = server.hub.Talk().Stop(humanCtx, busy.device.ID) })

	task := newScheduledExecTask(t, server, "全部失败", []string{busy.device.ID}, time.Now().Add(-time.Second), nil)
	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, broadcastExecFrameBytes), time.Millisecond), time.Now())

	final := execTaskByID(t, server, task.ID)
	if final.Status != "failed" {
		t.Fatalf("全部设备失败应为 failed：%q", final.Status)
	}
	if final.OkDevices != 0 || final.FailedDevices != 1 {
		t.Fatalf("全部失败计数不符：%+v", final)
	}
	want := "全部设备播送失败：设备被人工会话占用，已跳过"
	if final.Error != want {
		t.Fatalf("全部失败文案不符：got %q want %q", final.Error, want)
	}
}

// 超时：单任务总时长上限到点后强制停止，任务 failed，原因「超过时长上限」。
func TestScheduledBroadcastTimeoutStops(t *testing.T) {
	server, _, _ := newTestServer(t)
	adapter := newExecFakeAdapter("cam_exec_timeout")
	execAttachAdapter(t, server, adapter)

	const totalFrames = 400
	task := newScheduledExecTask(t, server, "超时停止", []string{adapter.device.ID}, time.Now().Add(-time.Second), nil)
	start := time.Now()
	server.runDueBroadcastTasks(context.Background(), broadcastExecOptions{
		DecodedALaw:   bytes.Repeat([]byte{0xD5}, totalFrames*broadcastExecFrameBytes),
		FrameInterval: 20 * time.Millisecond,
		MaxDuration:   70 * time.Millisecond,
	}, time.Now())
	elapsed := time.Since(start)

	final := execTaskByID(t, server, task.ID)
	if final.Status != "failed" {
		t.Fatalf("超时任务应为 failed：%q", final.Status)
	}
	if final.OkDevices != 0 || final.FailedDevices != 1 {
		t.Fatalf("超时任务计数不符：%+v", final)
	}
	if final.Error != broadcastExecErrTimeout {
		t.Fatalf("超时原因应为「%s」：%q", broadcastExecErrTimeout, final.Error)
	}
	if got := adapter.frames.Load(); got == 0 || int(got) >= totalFrames {
		t.Fatalf("超时应发送部分帧后强制停止：已发送 %d / %d 帧", got, totalFrames)
	}
	if adapter.opens.Load() != 1 || adapter.ends.Load() != 1 {
		t.Fatalf("超时后应断开设备链路：opens=%d ends=%d", adapter.opens.Load(), adapter.ends.Load())
	}
	if elapsed > 2*time.Second {
		t.Fatalf("超时后未及时停止：耗时 %v", elapsed)
	}
	// 强制停止后设备控制锁应已释放：人工会话可以立即接管同一设备。
	humanCtx := control.WithHumanSessionValue(context.Background(), control.HumanSession{
		UserID:    "admin",
		Role:      model.RoleAdmin,
		SessionID: "exec-test-takeover",
		IssuedAt:  time.Now(),
	})
	if err := server.hub.Talk().StartBroadcast(humanCtx, adapter.device.ID); err != nil {
		t.Fatalf("超时停止后控制锁未释放，人工会话无法接管：%v", err)
	}
	_ = server.hub.Talk().Stop(humanCtx, adapter.device.ID)
}

// 无 ffmpeg 时任务 failed 并给出「缺少转码工具」原因，不 panic、不建链、不发帧。
func TestScheduledBroadcastMissingFFmpeg(t *testing.T) {
	const noSuchFFmpeg = "camera-hub-no-such-ffmpeg-binary"

	t.Run("媒体音频", func(t *testing.T) {
		server, _, _ := newTestServer(t)
		adapter := newExecFakeAdapter("cam_exec_no_ffmpeg_media")
		execAttachAdapter(t, server, adapter)

		item, err := server.broadcastMedia.save("exec-test.wav", []byte("RIFF....WAVEfmt ....data...."))
		if err != nil {
			t.Fatalf("写入测试媒体失败: %v", err)
		}
		task := newScheduledExecTask(t, server, "无 ffmpeg（媒体）", []string{adapter.device.ID}, time.Now().Add(-time.Second), func(task *broadcastTask) {
			task.MediaIDs = []string{item.ID}
			task.Text = ""
			task.Voice = ""
		})
		server.runDueBroadcastTasks(context.Background(), broadcastExecOptions{FFmpegBin: noSuchFFmpeg, FrameInterval: time.Millisecond}, time.Now())

		final := execTaskByID(t, server, task.ID)
		if final.Status != "failed" {
			t.Fatalf("缺少 ffmpeg 时任务应为 failed：%q", final.Status)
		}
		if final.OkDevices != 0 || final.FailedDevices != 1 {
			t.Fatalf("缺少 ffmpeg 时计数不符：%+v", final)
		}
		if !strings.Contains(final.Error, "缺少转码工具") || !strings.Contains(final.Error, "ffmpeg") {
			t.Fatalf("缺少 ffmpeg 时原因应写明缺少转码工具：%q", final.Error)
		}
		if !strings.HasPrefix(final.Error, "广播音频准备失败：") {
			t.Fatalf("音频准备失败应带固定前缀：%q", final.Error)
		}
		if adapter.opens.Load() != 0 || adapter.frames.Load() != 0 {
			t.Fatalf("音频准备失败后不得建链或发送：opens=%d frames=%d", adapter.opens.Load(), adapter.frames.Load())
		}
	})

	t.Run("文字合成", func(t *testing.T) {
		server, _, _ := newTestServer(t)
		adapter := newExecFakeAdapter("cam_exec_no_ffmpeg_text")
		execAttachAdapter(t, server, adapter)

		task := newScheduledExecTask(t, server, "无 ffmpeg（文字）", []string{adapter.device.ID}, time.Now().Add(-time.Second), nil)
		server.runDueBroadcastTasks(context.Background(), broadcastExecOptions{FFmpegBin: noSuchFFmpeg, FrameInterval: time.Millisecond}, time.Now())

		final := execTaskByID(t, server, task.ID)
		if final.Status != "failed" {
			t.Fatalf("缺少转码工具时任务应为 failed：%q", final.Status)
		}
		if final.OkDevices != 0 || final.FailedDevices != 1 {
			t.Fatalf("缺少转码工具时计数不符：%+v", final)
		}
		// espeak-ng 存在而 ffmpeg 缺失时原因是 ffmpeg；两者都缺失时原因是 espeak-ng。都属「缺少转码工具」。
		if !strings.Contains(final.Error, "缺少转码工具") {
			t.Fatalf("文字任务缺少转码工具时原因不符：%q", final.Error)
		}
		if adapter.opens.Load() != 0 || adapter.frames.Load() != 0 {
			t.Fatalf("音频准备失败后不得建链或发送：opens=%d frames=%d", adapter.opens.Load(), adapter.frames.Load())
		}
	})

	t.Run("媒体缺失", func(t *testing.T) {
		server, _, _ := newTestServer(t)
		adapter := newExecFakeAdapter("cam_exec_missing_media")
		execAttachAdapter(t, server, adapter)

		task := newScheduledExecTask(t, server, "媒体缺失", []string{adapter.device.ID}, time.Now().Add(-time.Second), func(task *broadcastTask) {
			task.MediaIDs = []string{"0123456789abcdef"}
			task.Text = ""
			task.Voice = ""
		})
		server.runDueBroadcastTasks(context.Background(), broadcastExecOptions{FrameInterval: time.Millisecond}, time.Now())

		final := execTaskByID(t, server, task.ID)
		if final.Status != "failed" || final.FailedDevices != 1 || final.OkDevices != 0 {
			t.Fatalf("媒体缺失时任务应 failed 且计 1 台失败：%+v", final)
		}
		if !strings.Contains(final.Error, "音频不存在或已删除") {
			t.Fatalf("媒体缺失原因不符：%q", final.Error)
		}
		if adapter.opens.Load() != 0 || adapter.frames.Load() != 0 {
			t.Fatalf("媒体缺失时不得建链或发送：opens=%d frames=%d", adapter.opens.Load(), adapter.frames.Load())
		}
	})
}

// 错过执行时间窗（如进程停机期间到点）：明确置 failed、不补播，且该文案经任务列表 API 原样可见。
func TestScheduledBroadcastMissedWindowNotReplayed(t *testing.T) {
	server, auth, _ := newTestServer(t)
	adapter := newExecFakeAdapter("cam_exec_missed")
	execAttachAdapter(t, server, adapter)

	now := time.Now()
	stale := newScheduledExecTask(t, server, "已错过时间窗", []string{adapter.device.ID}, now.Add(-2*time.Minute), nil)
	future := newScheduledExecTask(t, server, "尚未到点", []string{adapter.device.ID}, now.Add(time.Hour), nil)
	fresh := newScheduledExecTask(t, server, "刚过时间窗", []string{adapter.device.ID}, now.Add(-5*time.Second), nil)

	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, broadcastExecFrameBytes), time.Millisecond), now)

	staleGot := execTaskByID(t, server, stale.ID)
	if staleGot.Status != "failed" || staleGot.OkDevices != 0 || staleGot.FailedDevices != 1 {
		t.Fatalf("错过时间窗的任务应 failed 且计 1 台失败：%+v", staleGot)
	}
	if staleGot.Error != broadcastExecErrMissed {
		t.Fatalf("错过时间窗文案不符：%q", staleGot.Error)
	}
	if staleGot.StartedAt != "" {
		t.Fatalf("错过时间窗的任务不得被认领为 running（不应有 StartedAt）：%q", staleGot.StartedAt)
	}

	futureGot := execTaskByID(t, server, future.ID)
	futureAt, _ := time.Parse(time.RFC3339, futureGot.ScheduledAt)
	if futureGot.Status != "scheduled" || futureAt.IsZero() {
		t.Fatalf("未到点任务应保持 scheduled：%+v", futureGot)
	}

	freshGot := execTaskByID(t, server, fresh.ID)
	if freshGot.Status != "done" || freshGot.OkDevices != 1 {
		t.Fatalf("窗口内到点任务应正常执行：%+v", freshGot)
	}
	if adapter.opens.Load() != 1 {
		t.Fatalf("只有窗口内的任务可以建链：opens=%d", adapter.opens.Load())
	}

	// Error 必须原样出现在任务列表响应里（未被 sanitize 改写/丢弃）。
	header := adminHeader(t, auth)
	rec := doRequest(t, server, http.MethodGet, "/api/v1/broadcast/tasks", header, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("读取任务列表失败：status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Items []broadcastTask `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析任务列表失败: %v", err)
	}
	found := false
	for _, item := range payload.Items {
		if item.ID == stale.ID {
			found = true
			if item.Error != broadcastExecErrMissed {
				t.Fatalf("任务列表响应中的 Error 应原样为「%s」：%q", broadcastExecErrMissed, item.Error)
			}
			if item.Status != "failed" {
				t.Fatalf("任务列表响应中的状态应为 failed：%q", item.Status)
			}
		}
	}
	if !found {
		t.Fatal("任务列表响应中未找到错过的任务")
	}
}

// 同一时刻到点的多个任务：先整批认领再顺序执行，第二个任务不会因排队被判成「已错过」。
func TestScheduledBroadcastSameTimeTasksBothRun(t *testing.T) {
	server, _, _ := newTestServer(t)
	first := newExecFakeAdapter("cam_exec_same_a")
	second := newExecFakeAdapter("cam_exec_same_b")
	execAttachAdapter(t, server, first)
	execAttachAdapter(t, server, second)

	at := time.Now().Add(-time.Second)
	taskA := newScheduledExecTask(t, server, "同点任务 A", []string{first.device.ID}, at, nil)
	taskB := newScheduledExecTask(t, server, "同点任务 B", []string{second.device.ID}, at, nil)

	// 一次性扫描：两条任务都必须在同一轮里被认领并完成。
	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, broadcastExecFrameBytes), time.Millisecond), time.Now())

	for _, tc := range []struct {
		name    string
		id      string
		adapter *execFakeAdapter
	}{
		{"同点任务 A", taskA.ID, first},
		{"同点任务 B", taskB.ID, second},
	} {
		got := execTaskByID(t, server, tc.id)
		if got.Status != "done" || got.OkDevices != 1 || got.FailedDevices != 0 {
			t.Fatalf("%s 应成功完成：%+v", tc.name, got)
		}
		if tc.adapter.opens.Load() != 1 || tc.adapter.frames.Load() != 1 || tc.adapter.ends.Load() != 1 {
			t.Fatalf("%s 应完整播送一帧并释放链路：opens=%d frames=%d ends=%d", tc.name, tc.adapter.opens.Load(), tc.adapter.frames.Load(), tc.adapter.ends.Load())
		}
	}
}

// 设备级错误必须是固定中文原因，不得把底层错误（可能含地址/凭据）带进任务 Error。
func TestScheduledBroadcastDeviceFailureSanitized(t *testing.T) {
	server, _, _ := newTestServer(t)
	adapter := newExecFakeAdapter("cam_exec_write_err")
	adapter.writeErr = errors.New("rtsp://user:secret@10.0.0.9/stream token=abc123")
	execAttachAdapter(t, server, adapter)

	task := newScheduledExecTask(t, server, "底层错误脱敏", []string{adapter.device.ID}, time.Now().Add(-time.Second), nil)
	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, broadcastExecFrameBytes), time.Millisecond), time.Now())

	final := execTaskByID(t, server, task.ID)
	if final.Status != "failed" || final.FailedDevices != 1 || final.OkDevices != 0 {
		t.Fatalf("设备写入失败任务应 failed：%+v", final)
	}
	want := "全部设备播送失败：播送失败"
	if final.Error != want {
		t.Fatalf("设备级原因应收敛为固定中文：got %q want %q", final.Error, want)
	}
	for _, marker := range []string{"rtsp", "secret", "token", "10.0.0.9"} {
		if strings.Contains(strings.ToLower(final.Error), marker) {
			t.Fatalf("任务 Error 泄露了底层细节（%s）：%q", marker, final.Error)
		}
	}
	if adapter.ends.Load() != 1 {
		t.Fatalf("写入失败后应释放链路：ends=%d", adapter.ends.Load())
	}
}

// 只认领 status==scheduled 的到点任务：前端人工会话的 pending 任务（立即播送）和已取消的 canceled 任务都不能被碰。
func TestScheduledBroadcastIgnoresPendingAndCanceledTasks(t *testing.T) {
	server, _, _ := newTestServer(t)
	manual := newExecFakeAdapter("cam_exec_pending")
	canceledAdapter := newExecFakeAdapter("cam_exec_canceled")
	live := newExecFakeAdapter("cam_exec_live")
	execAttachAdapter(t, server, manual)
	execAttachAdapter(t, server, canceledAdapter)
	execAttachAdapter(t, server, live)
	now := time.Now()

	// pending：前端的立即播送任务，由人工会话驱动。即使带着过去的 scheduled_at，也不是定时任务。
	pending, err := server.broadcastTasks.create(broadcastTask{
		Name:        "立即播送（前端人工会话）",
		Status:      "pending",
		ScheduledAt: now.Add(-time.Hour).UTC().Format(time.RFC3339),
		DeviceIDs:   []string{manual.device.ID},
		Text:        "立即播送",
	})
	if err != nil {
		t.Fatalf("创建 pending 任务失败: %v", err)
	}

	// canceled：用户已主动取消的到点任务，既不能复活成 running，也不能被改写成 failed。
	canceled, err := server.broadcastTasks.create(broadcastTask{
		Name:        "已取消的定时任务",
		Status:      "canceled",
		ScheduledAt: now.Add(-2 * time.Minute).UTC().Format(time.RFC3339),
		DeviceIDs:   []string{canceledAdapter.device.ID},
		Text:        "已取消",
		EndedAt:     now.Add(-time.Minute).UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("创建 canceled 任务失败: %v", err)
	}

	// 对照组：同轮里真正到点的 scheduled 任务必须照常执行，证明执行器这一轮确实在工作。
	target := newScheduledExecTask(t, server, "同轮到点的定时任务", []string{live.device.ID}, now.Add(-time.Second), nil)
	server.runDueBroadcastTasks(context.Background(), execOpts(bytes.Repeat([]byte{0xD5}, broadcastExecFrameBytes), time.Millisecond), now)

	if got := execTaskByID(t, server, target.ID); got.Status != "done" || got.OkDevices != 1 {
		t.Fatalf("同轮的 scheduled 到点任务应正常完成：%+v", got)
	}
	if live.opens.Load() != 1 || live.frames.Load() != 1 {
		t.Fatalf("对照任务应恰好建链一次、发送一帧：opens=%d frames=%d", live.opens.Load(), live.frames.Load())
	}

	if got := execTaskByID(t, server, pending.ID); got.Status != "pending" || got.StartedAt != "" || got.EndedAt != "" || got.Error != "" {
		t.Fatalf("pending 任务不得被执行器触碰：%+v", got)
	}
	if manual.opens.Load() != 0 || manual.frames.Load() != 0 {
		t.Fatalf("pending 任务对应的设备不得被执行器打开：opens=%d frames=%d", manual.opens.Load(), manual.frames.Load())
	}

	if got := execTaskByID(t, server, canceled.ID); got.Status != "canceled" || got.Error != "" || got.StartedAt != "" || got.FailedDevices != 0 {
		t.Fatalf("canceled 任务不得被认领或改成 failed：%+v", got)
	}
	if got := execTaskByID(t, server, canceled.ID); got.OkDevices != 0 {
		t.Fatalf("canceled 任务不得被记成功：%+v", got)
	}
	if canceledAdapter.opens.Load() != 0 || canceledAdapter.frames.Load() != 0 {
		t.Fatalf("canceled 任务对应的设备不得被执行器打开：opens=%d frames=%d", canceledAdapter.opens.Load(), canceledAdapter.frames.Load())
	}
}

// 认领前复核：从扫描到置 running 之间的时间窗里，任务若被取消、删除，或错过窗口后被取消，执行器都不能再动它。
func TestScheduledBroadcastRechecksBeforeClaim(t *testing.T) {
	t.Run("时间窗内被取消", func(t *testing.T) {
		server, _, _ := newTestServer(t)
		adapter := newExecFakeAdapter("cam_exec_race_cancel")
		execAttachAdapter(t, server, adapter)
		task := newScheduledExecTask(t, server, "认领前被取消", []string{adapter.device.ID}, time.Now().Add(-time.Second), nil)

		opt := execOpts(bytes.Repeat([]byte{0xD5}, broadcastExecFrameBytes), time.Millisecond)
		opt.BeforeClaim = func(id string) {
			if id != task.ID {
				return
			}
			if _, err := server.broadcastTasks.update(id, broadcastTask{Status: "canceled"}); err != nil {
				t.Errorf("模拟用户取消任务失败: %v", err)
			}
		}
		server.runDueBroadcastTasks(context.Background(), opt, time.Now())

		got := execTaskByID(t, server, task.ID)
		if got.Status != "canceled" {
			t.Fatalf("已被取消的任务不得被抢回执行：status=%q", got.Status)
		}
		// 用户取消本身会由状态机写入 EndedAt；这里只要求执行器没有写入任何执行结果。
		if got.StartedAt != "" || got.Error != "" || got.OkDevices != 0 || got.FailedDevices != 0 {
			t.Fatalf("取消后的任务不应带任何执行结果：%+v", got)
		}
		if adapter.opens.Load() != 0 || adapter.frames.Load() != 0 {
			t.Fatalf("已取消的任务不得建链或发送：opens=%d frames=%d", adapter.opens.Load(), adapter.frames.Load())
		}
	})

	t.Run("时间窗内被删除", func(t *testing.T) {
		server, _, _ := newTestServer(t)
		adapter := newExecFakeAdapter("cam_exec_race_delete")
		execAttachAdapter(t, server, adapter)
		task := newScheduledExecTask(t, server, "认领前被删除", []string{adapter.device.ID}, time.Now().Add(-time.Second), nil)

		deleted := false
		opt := execOpts(bytes.Repeat([]byte{0xD5}, broadcastExecFrameBytes), time.Millisecond)
		opt.BeforeClaim = func(id string) {
			if id != task.ID || deleted {
				return
			}
			deleted = true
			if err := server.broadcastTasks.remove(id); err != nil {
				t.Errorf("模拟删除任务失败: %v", err)
			}
		}
		server.runDueBroadcastTasks(context.Background(), opt, time.Now())

		tasks, err := server.broadcastTasks.list(0)
		if err != nil {
			t.Fatalf("读取任务列表失败: %v", err)
		}
		for _, item := range tasks {
			if item.ID == task.ID {
				t.Fatalf("已删除的任务被重新写回：%+v", item)
			}
		}
		if !deleted {
			t.Fatal("测试钩子未被调用，未真正模拟删除")
		}
		if adapter.opens.Load() != 0 || adapter.frames.Load() != 0 {
			t.Fatalf("已删除的任务不得建链或发送：opens=%d frames=%d", adapter.opens.Load(), adapter.frames.Load())
		}
	})

	t.Run("错过时间窗的任务被取消", func(t *testing.T) {
		server, _, _ := newTestServer(t)
		adapter := newExecFakeAdapter("cam_exec_missed_race")
		execAttachAdapter(t, server, adapter)
		now := time.Now()
		task := newScheduledExecTask(t, server, "错过窗口前被取消", []string{adapter.device.ID}, now.Add(-2*time.Minute), nil)

		opt := execOpts(bytes.Repeat([]byte{0xD5}, broadcastExecFrameBytes), time.Millisecond)
		opt.BeforeClaim = func(id string) {
			if id != task.ID {
				return
			}
			if _, err := server.broadcastTasks.update(id, broadcastTask{Status: "canceled"}); err != nil {
				t.Errorf("模拟用户取消任务失败: %v", err)
			}
		}
		server.runDueBroadcastTasks(context.Background(), opt, now)

		got := execTaskByID(t, server, task.ID)
		if got.Status != "canceled" {
			t.Fatalf("用户已取消的任务不得被改写成 failed：status=%q", got.Status)
		}
		if got.Error != "" || got.StartedAt != "" || got.FailedDevices != 0 || got.OkDevices != 0 {
			t.Fatalf("已取消任务不应带失败原因或结果：%+v", got)
		}
		if adapter.opens.Load() != 0 || adapter.frames.Load() != 0 {
			t.Fatalf("已取消的任务不得建链或发送：opens=%d frames=%d", adapter.opens.Load(), adapter.frames.Load())
		}
	})
}

// 连接关闭后不再发任何请求，由后台执行器独立认领并发送全部音频帧。
func TestScheduledBroadcastAfterDisconnect(t *testing.T) {
	t.Run("frames", func(t *testing.T) { checkDisconnectedBroadcast(t, false) })
	t.Run("media", func(t *testing.T) {
		if _, err := exec.LookPath("ffmpeg"); err != nil {
			t.Skip("缺少本地 FFmpeg")
		}
		checkDisconnectedBroadcast(t, true)
	})
}

func checkDisconnectedBroadcast(t *testing.T, media bool) {
	t.Helper()
	server, auth, _ := newTestServer(t)
	adapter := newExecFakeAdapter("cam-gate")
	execAttachAdapter(t, server, adapter)
	header := adminHeader(t, auth)
	content := `"text":"测试"`
	opts := execOpts(make([]byte, 480), time.Millisecond)
	wantFrames := 3
	capture := &broadcastCapture{execFakeAdapter: adapter}
	if media {
		server.hub.adapters["cam-gate"] = capture
		rec := uploadMedia(t, server, header, "tail.wav", broadcastSyntheticWave(t))
		var uploaded struct{ Item broadcastMediaItem }
		if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &uploaded) != nil || uploaded.Item.ID == "" {
			t.Fatal("合成音频上传失败")
		}
		content = `"media_ids":["` + uploaded.Item.ID + `"]`
		opts = broadcastExecOptions{}
		wantFrames = 62 // 两帧音频（含尾音），另加 60 帧排空静音。
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.broadcastLoop(ctx, opts)
	}()
	defer func() { cancel(); <-done }()
	at := time.Now().Truncate(time.Second).Add(2 * time.Second)
	body := `{"device_ids":["cam-gate"],` + content + `,"scheduled_at":"` + at.UTC().Format(time.RFC3339) + `"}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, httpServer.URL+"/api/v1/broadcast/tasks", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", header)
	req.Header.Set("Content-Type", "application/json")
	req.Close = true
	res, err := httpServer.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var created struct{ Item broadcastTask }
	err = json.NewDecoder(res.Body).Decode(&created)
	res.Body.Close()
	httpServer.CloseClientConnections()
	if err != nil || res.StatusCode != http.StatusCreated || created.Item.Status != "scheduled" || !time.Now().Before(at) {
		t.Fatalf("未能在预约时间前断开，HTTP %d", res.StatusCode)
	}
	for time.Now().Before(at.Add(4 * time.Second)) {
		task := execTaskByID(t, server, created.Item.ID)
		if task.Status == "done" {
			times := adapter.times()
			if len(times) != wantFrames || times[0].Before(at) || adapter.opens.Load() != 1 || adapter.ends.Load() != 1 {
				t.Fatalf("断开后播送时间或帧数异常，收到 %d 帧", len(times))
			}
			if media {
				audio := capture.audio.Bytes()
				if len(audio) != wantFrames*160 || audio[160] != 0xaa || !bytes.Equal(audio[161:], bytes.Repeat([]byte{0xd5}, len(audio)-161)) {
					t.Fatal("断开后音频尾样本或静音异常")
				}
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("断开后任务未完成")
}

func TestScheduledBroadcastTransportFailureIsNotSafetyStop(t *testing.T) {
	server, _, _ := newTestServer(t)
	gb := newExecFakeAdapter("test-gb")
	gb.device.Protocol = model.ProtocolGB28181
	gb.talkErr = model.ErrUnauthorized
	xm := newExecFakeAdapter("test-mi")
	xm.device.Protocol = model.ProtocolXiaomi
	xm.writeErr = model.ErrDisabled
	offline := newExecFakeAdapter("test-offline")
	offline.talkErr = model.ErrDisabled
	for _, adapter := range []*execFakeAdapter{gb, xm, offline} {
		execAttachAdapter(t, server, adapter)
	}
	task := newScheduledExecTask(t, server, "混合设备", []string{gb.device.ID, xm.device.ID, offline.device.ID}, time.Now().Add(-time.Second), nil)
	server.runDueBroadcastTasks(t.Context(), execOpts([]byte{1}, time.Millisecond), time.Now())
	got := execTaskByID(t, server, task.ID)
	if !server.hub.Safety().TalkEnabled() || got.Status != "failed" || got.FailedDevices != 3 || strings.Contains(got.Error, "安全态") ||
		!strings.Contains(got.Error, "广播授权") || !strings.Contains(got.Error, "音频通道未建立") || !strings.Contains(got.Error, "音频通道已中断") {
		t.Fatalf("incorrect reason for mixed failures: %s", got.Error)
	}
	if xm.ends.Load() != 1 || gb.ends.Load() != 1 || offline.ends.Load() != 1 {
		t.Fatal("failed broadcasts did not release their channels")
	}
}

func TestBroadcastImmediateServerExecution(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)
	adapter := newExecFakeAdapter("cam-gate")
	adapter.device.Protocol = model.ProtocolGB28181
	execAttachAdapter(t, server, adapter)
	rec := doRequest(t, server, "POST", "/api/v1/broadcast/tasks", header, `{"device_ids":["cam-gate"],"text":"你好"}`)
	var created struct{ Item broadcastTask }
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || rec.Code != 201 {
		t.Fatal("创建失败")
	}
	select {
	case <-server.broadcastTasks.wake:
	default:
		t.Fatal("未唤醒执行器")
	}
	server.runDueBroadcastTasks(t.Context(), execOpts([]byte{1}, time.Millisecond), time.Now())
	if task := execTaskByID(t, server, created.Item.ID); task.Status != "done" || adapter.mode != model.TalkBroadcast || adapter.ends.Load() != 1 {
		t.Fatalf("服务端国标播送异常 %s %v", task.Status, adapter.mode)
	}
}

func TestBroadcastSpeechTail(t *testing.T) {
	raw, err := finishBroadcastALaw([]byte{1}, []byte{2, 3})
	if err != nil || len(raw) != 11603 || raw[0] != 1 || raw[2001] != 2 || raw[2002] != 3 || !bytes.Equal(raw[2003:], bytes.Repeat([]byte{0xd5}, 9600)) {
		t.Fatal("媒体与语音顺序或末尾静音异常")
	}
	if _, err := finishBroadcastALaw(make([]byte, broadcastExecMaxALawBytes), []byte{1}); !errors.Is(err, errBroadcastAudioTooLong) {
		t.Fatal("拼接后超过时长须拒绝")
	}
}
