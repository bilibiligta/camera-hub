package protocol

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestEnsureStreamUsesPut 验证流注册使用 PUT（新版 go2rtc / PTZ fork 要求）。
// 回归场景：旧实现用 POST /api/streams?name=&src=，fork 里 POST 只用于 dst 重定向，
// 无 dst 返回 400，导致所有摄像头都注册失败、看不到画面。
func TestEnsureStreamUsesPut(t *testing.T) {
	var gotMethod string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/streams" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotMethod = r.Method
		if r.Method == http.MethodPost && r.URL.Query().Get("dst") == "" {
			// 模拟 fork 行为：POST 无 dst 返回 400
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(fake.Close)

	client := &Go2RTCClient{BaseURL: fake.URL, HTTP: fake.Client()}
	if err := client.EnsureStream(context.Background(), "cam-1", "rtsp://10.0.0.5/stream"); err != nil {
		t.Fatalf("EnsureStream 失败: %v", err)
	}
	if gotMethod != http.MethodPut {
		t.Fatalf("注册方法 = %s, want PUT（fork 要求 PUT，POST 会 400）", gotMethod)
	}
}

// TestEnsureStreamFallbackPost 验证 PUT 返回 405 时回退 POST（兼容旧版 go2rtc）。
func TestEnsureStreamFallbackPost(t *testing.T) {
	var methods []string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusMethodNotAllowed) // 旧版不支持 PUT
			return
		}
		w.WriteHeader(http.StatusOK) // 旧版 POST 注册成功
	}))
	t.Cleanup(fake.Close)

	client := &Go2RTCClient{BaseURL: fake.URL, HTTP: fake.Client()}
	if err := client.EnsureStream(context.Background(), "cam-2", "rtsp://10.0.0.6/stream"); err != nil {
		t.Fatalf("EnsureStream 回退 POST 失败: %v", err)
	}
	if len(methods) != 2 || methods[0] != http.MethodPut || methods[1] != http.MethodPost {
		t.Fatalf("方法序列 = %v, want [PUT POST]", methods)
	}
}

// TestDeleteStreamUsesSrc 验证删除流使用 src 参数（fork 读 src 作为流名）。
func TestDeleteStreamUsesSrc(t *testing.T) {
	var gotSrc string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			gotSrc = r.URL.Query().Get("src")
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(fake.Close)

	client := &Go2RTCClient{BaseURL: fake.URL, HTTP: fake.Client()}
	if err := client.DeleteStream(context.Background(), "cam-3"); err != nil {
		t.Fatalf("DeleteStream 失败: %v", err)
	}
	if gotSrc != "cam-3" {
		t.Fatalf("删除 src = %q, want cam-3", gotSrc)
	}
}
