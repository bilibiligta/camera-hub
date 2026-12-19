package gb28181

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// TestH264SourceHTTP 验证本地环回源能输出 Annex-B 字节流。
func TestH264SourceHTTP(t *testing.T) {
	source := newH264Source("127.0.0.1:0")
	if err := source.start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.close() }()

	name := "gb28181-34020000001320000001"
	source.ensure(name)
	frame := annexB([][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}})
	source.publish(name, [][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}}, true)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source.url(name), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("源服务状态码 %d", resp.StatusCode)
	}
	got := make([]byte, len(frame))
	if _, err := io.ReadFull(resp.Body, got); err != nil {
		t.Fatalf("读取帧失败: %v", err)
	}
	for i := range frame {
		if got[i] != frame[i] {
			t.Fatalf("帧内容不符: got %x want %x", got, frame)
		}
	}
}

// TestH264SourceRejectsInvalidName 验证非法流名无法访问（路径穿越防护）。
func TestH264SourceRejectsInvalidName(t *testing.T) {
	source := newH264Source("127.0.0.1:0")
	if err := source.start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.close() }()
	resp, err := http.Get(source.url("../../etc/passwd"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("非法流名应返回 404，实际 %d", resp.StatusCode)
	}
}
