package api

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 广播中心（媒体库 + 任务记录）的接口测试。
//
// 覆盖重点：鉴权、上传格式与容量校验、0600 持久化、任务状态机、定时时间校验。
// 注意：这些接口只存文件与状态，不驱动执行器，因此测试不涉及对讲通道。
func TestBroadcastVolumeSurvivesRecordingMove(t *testing.T) {
	first, auth, dir := newTestServer(t)
	defer first.hub.Close()
	header := adminHeader(t, auth)
	volume := filepath.Join(dir, "mounted", "broadcast")
	first.hub.config.BroadcastDir = volume
	s := NewServer(first.hub, auth, "")
	data := broadcastSyntheticWave(t)
	rec := uploadMedia(t, s, header, "clip.wav", data)
	var uploaded struct{ Item broadcastMediaItem }
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &uploaded) != nil || uploaded.Item.ID == "" {
		t.Fatal("upload failed")
	}
	body := `{"device_ids":["speaker"],"media_ids":["` + uploaded.Item.ID + `"]}`
	if doRequest(t, s, "POST", "/api/v1/broadcast/tasks", header, body).Code != 201 {
		t.Fatal("task creation failed")
	}
	second, auth2, dir2 := newTestServer(t)
	defer second.hub.Close()
	second.hub.config.BroadcastDir = volume
	second.hub.config.Record.Dir = filepath.Join(dir2, "nas", "new")
	restored := NewServer(second.hub, auth2, "")
	tasks, err := restored.broadcastTasks.list(0)
	if err != nil || len(tasks) != 1 || len(tasks[0].MediaIDs) != 1 || tasks[0].MediaIDs[0] != uploaded.Item.ID {
		t.Fatal("task lost after restart")
	}
	download := doRequest(t, restored, "GET", "/api/v1/broadcast/media/"+uploaded.Item.ID, adminHeader(t, auth2), "")
	if download.Code != 200 || !bytes.Equal(download.Body.Bytes(), data) {
		t.Fatal("media lost after restart")
	}
	for _, name := range []string{"index.json", "tasks.json", uploaded.Item.ID + ".wav"} {
		if _, err := os.Stat(filepath.Join(volume, name)); err != nil {
			t.Fatal("missing file in designated volume")
		}
	}
}

func TestBroadcastMediaAuth(t *testing.T) {
	server, auth, _ := newTestServer(t)
	// 先建好管理员，避免首次运行门禁返回 503；再故意不带令牌。
	if err := auth.Setup("admin", testPassword); err != nil {
		t.Fatalf("设置管理员账号失败: %v", err)
	}
	if rec := doRequest(t, server, "GET", "/api/v1/broadcast/media", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录读取媒体库应 401，实际 %d", rec.Code)
	}
	if rec := doRequest(t, server, "POST", "/api/v1/broadcast/tasks", "", "{}"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录创建任务应 401，实际 %d", rec.Code)
	}
}

// uploadMedia 以 multipart/form-data 上传一个音频文件。
func uploadMedia(t *testing.T, server *Server, header, name string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		t.Fatalf("构造 multipart 失败: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("写入 multipart 失败: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("关闭 multipart 失败: %v", err)
	}
	req := httptest.NewRequest("POST", "/api/v1/broadcast/media", &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", header)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	return rec
}

// TestBroadcastMediaLifecycle 覆盖上传 → 列表 → 下载 → 删除，并校验文件权限。
func TestBroadcastMediaLifecycle(t *testing.T) {
	server, auth, dir := newTestServer(t)
	header := adminHeader(t, auth)

	payload := []byte("RIFF....WAVEfmt fake-audio-payload")
	rec := uploadMedia(t, server, header, "开场提示.wav", payload)
	if rec.Code != http.StatusCreated {
		t.Fatalf("上传应 201，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Item broadcastMediaItem `json:"item"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("解析上传响应失败: %v", err)
	}
	if created.Item.ID == "" || created.Item.Size != int64(len(payload)) || created.Item.Ext != ".wav" {
		t.Fatalf("上传响应字段异常: %+v", created.Item)
	}
	if created.Item.Name != "开场提示.wav" {
		t.Fatalf("展示名应保留原名，实际 %q", created.Item.Name)
	}

	// 索引与音频文件都必须 0600。广播数据目录取录像目录的父目录：测试夹具的录像目录是 <dir>/recordings。
	indexPath := filepath.Join(dir, "broadcast-media", "index.json")
	audioPath := filepath.Join(dir, "broadcast-media", created.Item.ID+".wav")
	for _, path := range []string{indexPath, audioPath} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("文件不存在 %s: %v", path, err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			t.Fatalf("%s 权限应为 0600，实际 %o", path, info.Mode().Perm())
		}
	}

	listRec := doRequest(t, server, "GET", "/api/v1/broadcast/media", header, "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("列表应 200，实际 %d", listRec.Code)
	}
	var list struct {
		Items      []broadcastMediaItem `json:"items"`
		TotalBytes int64                `json:"total_bytes"`
		LimitBytes int64                `json:"limit_bytes"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil {
		t.Fatalf("解析列表失败: %v", err)
	}
	if len(list.Items) != 1 || list.TotalBytes != int64(len(payload)) || list.LimitBytes != broadcastMediaMaxTotal {
		t.Fatalf("列表内容异常: %+v", list)
	}

	download := doRequest(t, server, "GET", "/api/v1/broadcast/media/"+created.Item.ID, header, "")
	if download.Code != http.StatusOK || !bytes.Equal(download.Body.Bytes(), payload) {
		t.Fatalf("下载内容不符: code=%d body=%q", download.Code, download.Body.String())
	}
	if got := download.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("下载应禁止缓存，实际 %q", got)
	}

	if del := doRequest(t, server, "DELETE", "/api/v1/broadcast/media/"+created.Item.ID, header, ""); del.Code != http.StatusOK {
		t.Fatalf("删除应 200，实际 %d: %s", del.Code, del.Body.String())
	}
	if _, err := os.Stat(audioPath); !os.IsNotExist(err) {
		t.Fatalf("删除后音频文件应不存在，err=%v", err)
	}
	if again := doRequest(t, server, "GET", "/api/v1/broadcast/media/"+created.Item.ID, header, ""); again.Code != http.StatusNotFound {
		t.Fatalf("删除后下载应 404，实际 %d", again.Code)
	}
}

// TestBroadcastMediaRejectsBadUploads 校验扩展名、空内容与非法 ID。
func TestBroadcastMediaRejectsBadUploads(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)

	if rec := uploadMedia(t, server, header, "说明.txt", []byte("hello")); rec.Code != http.StatusBadRequest {
		t.Fatalf("不支持的扩展名应 400，实际 %d", rec.Code)
	}
	if rec := uploadMedia(t, server, header, "空.wav", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("空内容应 400，实际 %d", rec.Code)
	}
	// 非法路径穿越必须 404，且不触碰磁盘。
	if rec := doRequest(t, server, "GET", "/api/v1/broadcast/media/..%5C..%5Csettings", header, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("路径穿越应 404，实际 %d", rec.Code)
	}
	if rec := doRequest(t, server, "DELETE", "/api/v1/broadcast/media/deadbeef", header, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("非法 ID 删除应 404，实际 %d", rec.Code)
	}
}

// TestBroadcastTaskLifecycle 覆盖创建、状态机推进与终态不可变。
func TestBroadcastTaskLifecycle(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)

	body := `{"name":"晨间广播","device_ids":["cam-gate"],"media_ids":[],"text":"大家早上好"}`
	rec := doRequest(t, server, "POST", "/api/v1/broadcast/tasks", header, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("创建任务应 201，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Item broadcastTask `json:"item"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("解析创建响应失败: %v", err)
	}
	if created.Item.Status != "scheduled" || created.Item.ScheduledAt == "" || created.Item.TotalDevices != 1 || created.Item.Text != "大家早上好" {
		t.Fatalf("任务初始状态异常: %+v", created.Item)
	}

	path := "/api/v1/broadcast/tasks/" + created.Item.ID
	if upd := doRequest(t, server, "PATCH", path, header, `{"status":"running"}`); upd.Code != http.StatusConflict {
		t.Fatal("客户端不应能认领任务")
	}
	if _, err := server.broadcastTasks.update(created.Item.ID, broadcastTask{Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if del := doRequest(t, server, "DELETE", path, header, ""); del.Code != http.StatusConflict {
		t.Fatalf("运行中任务不可删除应 409，实际 %d", del.Code)
	}
	server.finishBroadcastTask(created.Item.ID, "done", 1, 0, "")
	finished := execTaskByID(t, server, created.Item.ID)
	if finished.Status != "done" || finished.OkDevices != 1 || finished.EndedAt == "" {
		t.Fatal("完成状态应带结束时间与结果")
	}
	if again := doRequest(t, server, "PATCH", path, header, `{"status":"running"}`); again.Code != http.StatusConflict {
		t.Fatalf("终态不可回退应 409，实际 %d", again.Code)
	}
	if del := doRequest(t, server, "DELETE", path, header, ""); del.Code != http.StatusOK {
		t.Fatalf("终态任务可删除，实际 %d", del.Code)
	}
}

// TestBroadcastTaskValidation 校验设备/音频/定时/语音参数的边界。
func TestBroadcastTaskValidation(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)
	cases := []struct {
		name string
		body string
		code int
	}{
		{"没有设备", `{"device_ids":[]}`, http.StatusBadRequest},
		{"设备标识非法", `{"device_ids":["..\\etc"]}`, http.StatusBadRequest},
		{"设备重复", `{"device_ids":["cam-gate","cam-gate"]}`, http.StatusBadRequest},
		{"音频标识非法", `{"device_ids":["cam-gate"],"media_ids":["nope"]}`, http.StatusBadRequest},
		{"定时时间过期", `{"device_ids":["cam-gate"],"scheduled_at":"2020-01-01T00:00:00Z"}`, http.StatusBadRequest},
		{"定时格式错误", `{"device_ids":["cam-gate"],"scheduled_at":"明天八点"}`, http.StatusBadRequest},
		{"文字过长", `{"device_ids":["cam-gate"],"text":"` + strings.Repeat("播", 201) + `"}`, http.StatusBadRequest},
		{"语音不在白名单", `{"device_ids":["cam-gate"],"text":"你好","voice":"fr"}`, http.StatusBadRequest},
		{"未来定时", `{"device_ids":["cam-gate"],"text":"你好","voice":"cmn","scheduled_at":"2099-01-01T08:00:00Z"}`, http.StatusCreated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := doRequest(t, server, "POST", "/api/v1/broadcast/tasks", header, tc.body); rec.Code != tc.code {
				t.Fatalf("%s 应 %d，实际 %d: %s", tc.name, tc.code, rec.Code, rec.Body.String())
			}
		})
	}
	// 未来定时建出的任务状态必须是 scheduled。
	list := doRequest(t, server, "GET", "/api/v1/broadcast/tasks", header, "")
	var tasks struct {
		Items []broadcastTask `json:"items"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &tasks); err != nil {
		t.Fatalf("解析任务列表失败: %v", err)
	}
	if len(tasks.Items) != 1 || tasks.Items[0].Status != "scheduled" || tasks.Items[0].ScheduledAt == "" {
		t.Fatalf("定时任务状态异常: %+v", tasks.Items)
	}
}

// TestBroadcastTaskErrorSanitized 确认错误摘要不会把凭据类文本写进任务记录。
func TestBroadcastTaskErrorSanitized(t *testing.T) {
	server, _, _ := newTestServer(t)
	task, err := server.broadcastTasks.create(broadcastTask{Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	server.finishBroadcastTask(task.ID, "failed", 0, 1, "token=secret")
	got := execTaskByID(t, server, task.ID)
	if got.Error == "" || strings.Contains(got.Error, "secret") {
		t.Fatal("记录未脱敏")
	}
}

func TestBroadcastLimitsAndReferences(t *testing.T) {
	server, auth, _ := newTestServer(t)
	header := adminHeader(t, auth)
	var item broadcastMediaItem
	var err error
	for i := 0; i < 20; i++ {
		item, err = server.broadcastMedia.save("file.wav", []byte{1})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := server.broadcastMedia.save("extra.wav", []byte{1}); err == nil {
		t.Fatal("媒体库超过20条")
	}
	path := "/api/v1/broadcast/media/" + item.ID
	if response := doRequest(t, server, "PATCH", path, header, `{"name":"新名称"}`); response.Code != 200 || !strings.Contains(response.Body.String(), "新名称") {
		t.Fatal("重命名失败")
	}
	body := `{"device_ids":["cam-gate"],"media_ids":["` + item.ID + `"]}`
	for i := 0; i < 20; i++ {
		if response := doRequest(t, server, "POST", "/api/v1/broadcast/tasks", header, body); response.Code != 201 {
			t.Fatal(response.Code)
		}
	}
	if response := doRequest(t, server, "POST", "/api/v1/broadcast/tasks", header, body); response.Code != 409 {
		t.Fatal("不能淘汰预约任务")
	}
	if response := doRequest(t, server, "DELETE", path, header, ""); response.Code != 409 {
		t.Fatal("不应允许删除未播完的素材")
	}
	items, err := server.broadcastTasks.list(0)
	if err != nil || len(items) != 20 {
		t.Fatal("任务列表异常")
	}
	if response := doRequest(t, server, "PATCH", "/api/v1/broadcast/tasks/"+items[0].ID, header, `{"status":"canceled"}`); response.Code != 200 {
		t.Fatal(response.Code)
	}
	if response := doRequest(t, server, "POST", "/api/v1/broadcast/tasks", header, body); response.Code != 201 {
		t.Fatal("应淘汰已取消任务")
	}
	if _, ok := server.findBroadcastTask(items[0].ID); ok {
		t.Fatal("仍保留已取消任务")
	}
}
