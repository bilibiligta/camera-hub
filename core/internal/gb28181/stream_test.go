package gb28181

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// TestMediaSourceHTTP 验证晚加入的客户端能收到节目表、关键帧与音频。
func TestMediaSourceHTTP(t *testing.T) {
	source := newMediaSource("127.0.0.1:0")
	if err := source.start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.close() }()

	name := "gb28181-34020000001320000001"
	feed := source.ensure(name)
	frame := annexB([][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}})
	feed.video([][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x80}}, 0, true, false)
	feed.video([][]byte{{0x65, 0x88}}, 90000, true, false)
	feed.audio("g711a", []byte{0xd5}, nil, 90000, 1)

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
	voice := bytes.Repeat([]byte{0xd5}, 160)
	feed.audio("g711a", voice, nil, 91800, len(voice))
	got := make([]byte, 4*tsSize)
	if _, err := io.ReadFull(resp.Body, got); err != nil {
		t.Fatalf("读取帧失败: %v", err)
	}
	if !bytes.Contains(got[tsSize:2*tsSize], []byte{tsAVC, 0xe1, 1, 0xf0, 0, tsPCMA, 0xe1, 2, 0xf0, 0}) || !bytes.HasSuffix(got[:3*tsSize], frame) || !bytes.HasSuffix(got, voice) {
		t.Fatal("缺少节目表、完整关键帧或音频")
	}
}

// TestMediaSourceRejectsInvalidName 验证非法流名无法访问（路径穿越防护）。
func TestMediaSourceRejectsInvalidName(t *testing.T) {
	source := newMediaSource("127.0.0.1:0")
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

func TestRemoveDuringStream(t *testing.T) {
	s := newMediaSource("127.0.0.1:0")
	frames, cancel := s.ensure("test").subscribe()
	s.remove("test")
	cancel()
	if _, ok := <-frames; ok {
		t.Fatal("stream still open")
	}
}
