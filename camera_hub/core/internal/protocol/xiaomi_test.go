package protocol

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"camera-hub/internal/model"
)

// TestXiaomiTranscodeSlotReleased 验证 HIGH-03 修复：
// 小米适配器删除/重建时归还转码额度，避免额度只增不减。
func TestXiaomiTranscodeSlotReleased(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := server.Client()
	go2rtc := &Go2RTCClient{BaseURL: server.URL, HTTP: client}
	limiter := NewTranscodeLimiter(1)
	cfg := model.DeviceConfig{
		ID:            "dev",
		Protocol:      model.ProtocolXiaomi,
		XiaomiDeviceID: "device-placeholder",
		TranscodeH264: true,
	}
	adapter := NewXiaomiAdapter(cfg, go2rtc, true, "H264", limiter)

	if _, err := adapter.StreamURL(context.Background()); err != nil {
		t.Fatalf("注册流失败: %v", err)
	}
	if limiter.Used() != 1 {
		t.Fatalf("应占用 1 个转码额度，实际 %d", limiter.Used())
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("关闭适配器失败: %v", err)
	}
	if limiter.Used() != 0 {
		t.Fatalf("Close 后应归还额度，实际仍占用 %d", limiter.Used())
	}

	// 重建适配器后可再次获得额度，证明无泄漏。
	rebuilt := NewXiaomiAdapter(cfg, go2rtc, true, "H264", limiter)
	if _, err := rebuilt.StreamURL(context.Background()); err != nil {
		t.Fatalf("重建后注册流失败: %v", err)
	}
	if limiter.Used() != 1 {
		t.Fatalf("重建后应重新占用额度，实际 %d", limiter.Used())
	}
	_ = rebuilt.Close()
}

// TestTranscodeLimiterCapacity 验证并发额度和上限。
func TestTranscodeLimiterCapacity(t *testing.T) {
	limiter := NewTranscodeLimiter(1)
	if !limiter.TryAcquire() {
		t.Fatal("首次获取额度应成功")
	}
	if limiter.TryAcquire() {
		t.Fatal("额度上限为 1，第二次获取应失败")
	}
	limiter.Release()
	if !limiter.TryAcquire() {
		t.Fatal("归还后应可再次获取")
	}
}
