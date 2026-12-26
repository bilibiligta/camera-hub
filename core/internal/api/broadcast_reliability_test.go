package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// 使用虚拟时钟走真正的扫描、HTTP 提交、持久化、播放和取消路径。
func TestBroadcastQueueWhileBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, auth, _ := newTestServer(t)
		header := adminHeader(t, auth)
		adapter := newExecFakeAdapter("speaker")
		execAttachAdapter(t, server, adapter)
		submit := func(at time.Time) broadcastTask {
			t.Helper()
			body := broadcastTask{DeviceIDs: []string{"speaker"}, Text: "测试"}
			if !at.IsZero() {
				body.ScheduledAt = at.UTC().Format(time.RFC3339)
			}
			payload, _ := json.Marshal(body)
			ctx, disconnect := context.WithCancel(t.Context())
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/broadcast/tasks", bytes.NewReader(payload))
			req.Header.Set("Authorization", header)
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			disconnect()
			var response struct{ Item broadcastTask }
			if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &response) != nil {
				t.Fatal("提交失败")
			}
			return response.Item
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		now := time.Now()
		first := submit(time.Time{})
		second := submit(now.Add(2 * time.Second))
		server.startBroadcastExecutor(ctx, execOpts(make([]byte, 65*8000), 20*time.Millisecond))
		time.Sleep(3 * time.Second)
		third := submit(time.Time{})
		canceled := submit(time.Time{})
		time.Sleep(time.Second)
		cancel := func(id string) {
			t.Helper()
			if rec := doRequest(t, server, http.MethodPatch, "/api/v1/broadcast/tasks/"+id, header, `{"status":"canceled"}`); rec.Code != 200 {
				t.Fatal("取消失败")
			}
		}
		cancel(canceled.ID)
		if adapter.opens.Load() != 1 {
			t.Fatal("排队任务抢占了当前设备")
		}
		time.Sleep(62 * time.Second)
		if execTaskByID(t, server, first.ID).Status != "done" || execTaskByID(t, server, second.ID).Status != "running" {
			t.Fatal("播送期间到点的预约任务未按顺序接续")
		}
		cancel(second.ID)
		time.Sleep(time.Second)
		if execTaskByID(t, server, third.ID).Status != "running" || adapter.opens.Load() != 3 || adapter.ends.Load() != 2 {
			t.Fatal("中断后未及时释放并接续即时任务")
		}
		cancel(third.ID)
		synctest.Wait()
		for _, id := range []string{second.ID, third.ID, canceled.ID} {
			if execTaskByID(t, server, id).Status != "canceled" {
				t.Fatal("取消状态被覆盖")
			}
		}
		if adapter.opens.Load() != 3 || adapter.ends.Load() != 3 {
			t.Fatal("存在残留会话或误播")
		}
	})
}

func TestBroadcastLimitsHTTP(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)
	data := make([]byte, 10*1024*1024+1)
	if rec := uploadMedia(t, server, header, "clip.wav", data); rec.Code != 413 {
		t.Fatalf("超过 10 MB 一字节应拒绝，实际 %d", rec.Code)
	}
	if rec := uploadMedia(t, server, header, "clip.wav", data[:len(data)-1]); rec.Code != 201 {
		t.Fatalf("正好 10 MB 应允许，实际 %d", rec.Code)
	}
	for i := 1; i <= 20; i++ {
		rec := uploadMedia(t, server, header, "clip.wav", []byte{1})
		if i < 20 && rec.Code != 201 || i == 20 && rec.Code != 400 {
			t.Fatalf("第 %d 个媒体返回 %d", i+1, rec.Code)
		}
	}
	items, total, err := server.broadcastMedia.list()
	if err != nil || len(items) != 20 || total != 10*1024*1024+19 {
		t.Fatal("媒体数量或容量错误")
	}
}

func TestBroadcastPrivateResponses(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)
	task, err := server.broadcastTasks.create(broadcastTask{Status: "failed", Error: "Authorization: synthetic-marker"})
	if err != nil {
		t.Fatal("创建失败")
	}
	for _, kind := range []string{"tasks", "media"} {
		rec := doRequest(t, server, "GET", "/api/v1/broadcast/"+kind, header, "")
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s 响应允许缓存", kind)
		}
		if strings.Contains(rec.Body.String(), "synthetic-marker") {
			t.Error("旧任务的底层错误被原样返回")
		}
	}
	rec := doRequest(t, server, "POST", "/api/v1/broadcast/tasks", header, `{"device_ids":["speaker"],"text":"first\u0000last"}`)
	if rec.Code != 400 {
		t.Error("包含截断符的文字应在提交时拒绝")
	}
	if err := server.broadcastTasks.remove(task.ID); err != nil {
		t.Fatal("清理失败")
	}
	server.broadcastMedia.dir = filepath.Join(server.broadcastMedia.dir, "private-fixture\x00")
	rec = doRequest(t, server, "GET", "/api/v1/broadcast/media", header, "")
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "private-fixture") {
		t.Error("存储错误暴露路径")
	}
}

type broadcastCapture struct {
	*execFakeAdapter
	audio bytes.Buffer
}

func (c *broadcastCapture) WriteTalkAudio(ctx context.Context, audio []byte) error {
	if err := c.execFakeAdapter.WriteTalkAudio(ctx, audio); err != nil {
		return err
	}
	_, err := c.audio.Write(audio)
	return err
}

func TestBroadcastFFmpegTailToDevice(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("缺少本地 FFmpeg")
	}
	server, _, _ := newTestServer(t)
	capture := &broadcastCapture{execFakeAdapter: newExecFakeAdapter("speaker")}
	execAttachAdapter(t, server, capture.execFakeAdapter)
	server.hub.adapters["speaker"] = capture
	wave := broadcastSyntheticWave(t)
	clip, err := server.broadcastMedia.save("tail.wav", wave)
	if err != nil {
		t.Fatal("保存失败")
	}
	task := newScheduledExecTask(t, server, "尾帧", []string{"speaker"}, time.Now(), func(task *broadcastTask) { task.MediaIDs = []string{clip.ID, clip.ID}; task.Text = "" })
	server.runDueBroadcastTasks(t.Context(), broadcastExecOptions{FrameInterval: time.Millisecond}, time.Now())
	audio := capture.audio.Bytes()
	if execTaskByID(t, server, task.ID).Status != "done" || capture.ends.Load() != 1 || len(audio) != 63*160 || audio[160] != 0xaa || audio[321] != 0xaa || !bytes.Equal(audio[322:], bytes.Repeat([]byte{0xd5}, len(audio)-322)) {
		t.Fatalf("重复片段、尾音、排空或停止异常，实发 %d 字节", len(audio))
	}
}

func TestBroadcastM4ASeekAndTail(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("缺少本地 FFmpeg")
	}
	// 常规 M4A 的索引在音频之后，解码需要回到文件开头。8 秒音频长于探测缓冲。
	path := filepath.Join(t.TempDir(), "clip.m4a")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=8", "-c:a", "aac", "-b:a", "96k", path)
	if err := cmd.Run(); err != nil {
		t.Fatal("合成测试音频失败")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal("读取测试文件失败")
	}
	defer f.Close()
	alaw, err := transcodeBroadcastALaw(ctx, f, "ffmpeg")
	if err != nil || len(alaw) < 8*8000-160 {
		t.Fatalf("M4A 丢失样本，实收 %d", len(alaw))
	}
}

func TestBroadcastCancelBlockedWrite(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)
	adapter := newExecFakeAdapter("speaker")
	adapter.firstFrame = make(chan struct{})
	adapter.writeGate = make(chan struct{})
	execAttachAdapter(t, server, adapter)
	task := newScheduledExecTask(t, server, "中止", []string{"speaker"}, time.Now(), nil)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.runDueBroadcastTasks(ctx, execOpts(make([]byte, 8000), time.Millisecond), time.Now())
	}()
	select {
	case <-adapter.firstFrame:
	case <-ctx.Done():
		t.Fatal("等待音频写入超时")
	}
	rec := doRequest(t, server, http.MethodPatch, "/api/v1/broadcast/tasks/"+task.ID, header, `{"status":"canceled"}`)
	if rec.Code != 200 {
		t.Fatal("取消失败")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("取消后写入仍阻塞")
	}
	if adapter.frames.Load() != 0 || adapter.ends.Load() != 1 || execTaskByID(t, server, task.ID).Status != "canceled" {
		t.Fatal("中止后仍发送音频、未释放设备或状态被回写")
	}
}

func TestBroadcastRejectInvalidPersistedVoice(t *testing.T) {
	server, _, _ := newTestServer(t)
	task := broadcastTask{Text: "测试", Voice: "unrecognized"}
	_, err := server.prepareBroadcastALaw(t.Context(), task, broadcastExecOptions{})
	if err == nil || !strings.Contains(err.Error(), "语音参数无效") {
		t.Fatal("旧索引中的未知音色必须在启动本地工具前拒绝")
	}
}

func broadcastSyntheticWave(t *testing.T) []byte {
	t.Helper()
	// 161 个合成样本，最后一个是非静音，恰好跨过 20ms 帧边界。
	wave := make([]byte, 44+161*2)
	copy(wave, "RIFF")
	copy(wave[8:], "WAVEfmt ")
	copy(wave[36:], "data")
	binary.LittleEndian.PutUint32(wave[16:], 16)
	binary.LittleEndian.PutUint16(wave[20:], 1) // PCM
	binary.LittleEndian.PutUint16(wave[22:], 1) // 单声道
	binary.LittleEndian.PutUint32(wave[24:], 8000)
	binary.LittleEndian.PutUint32(wave[28:], 16000)
	binary.LittleEndian.PutUint16(wave[32:], 2)
	binary.LittleEndian.PutUint16(wave[34:], 16)
	binary.LittleEndian.PutUint16(wave[len(wave)-2:], 32767)
	wave, err := finishWave(wave)
	if err != nil {
		t.Fatal("构造音频失败")
	}
	return wave
}

func TestBroadcastSpeechPipe(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("缺少本地 FFmpeg")
	}
	wave := broadcastSyntheticWave(t)
	audio, err := transcodeBroadcastALaw(t.Context(), bytes.NewReader(wave), "ffmpeg")
	if err != nil || len(audio) != 161 || audio[160] != 0xaa {
		t.Fatal("语音管道丢失尾音")
	}
	block, err := finishBroadcastALaw(nil, audio)
	if err != nil || len(block) != 161+9600 || block[160] != 0xaa || !bytes.Equal(block[161:], bytes.Repeat([]byte{0xd5}, 9600)) {
		t.Fatal("语音尾音或排空静音异常")
	}
	if audio, err := transcodeBroadcastALaw(t.Context(), bytes.NewReader(wave[:len(wave)-1]), "ffmpeg"); err == nil || len(audio) != 0 {
		t.Fatal("音频截断时不能提交残缺片段")
	}
}
