package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
)

// 通过 CAMERA_HUB_GO2RTC_TEST_BIN 指定随项目部署的 go2rtc 可执行文件。
// 只启用测试所需模块，所有服务和合成媒体均限制在本机。
func localMediaTestServer(t *testing.T) *Go2RTCClient {
	t.Helper()
	return localMediaTestServerRTSP(t, "")
}

func localMediaTestServerRTSP(t *testing.T, rtspAddr string) *Go2RTCClient {
	t.Helper()
	bin := os.Getenv("CAMERA_HUB_GO2RTC_TEST_BIN")
	if bin == "" {
		t.Skip("set CAMERA_HUB_GO2RTC_TEST_BIN for local media integration")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	config := fmt.Sprintf(`{"app":{"modules":["api","http","rtsp","exec","ffmpeg","xiaomi","multitrans"]},"api":{"listen":"%s"},"rtsp":{"listen":"%s"},"log":{"level":"disabled","output":"none"}}`, addr, rtspAddr)
	cmd := exec.CommandContext(t.Context(), bin, "-c", config)
	cmd.Dir = t.TempDir()
	cmd.Env = xiaomiEncoderEnv()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	client := &Go2RTCClient{BaseURL: "http://" + addr, HTTP: &http.Client{Timeout: 12 * time.Second}, MemoryOnly: true}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		resp, err := client.HTTP.Get(client.BaseURL + "/api/streams")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return client
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("local go2rtc failed to start")
	return nil
}

func TestXiaomiPreviewGo2RTCIntegration(t *testing.T) {
	client := localMediaTestServer(t)
	adapter := NewXiaomiAdapter(model.DeviceConfig{ID: "synthetic", XiaomiDeviceID: "xiaomi://127.0.0.1", TranscodeH264: true}, client, true, "H264", NewTranscodeLimiter(1))
	defer adapter.Close()
	if _, err := adapter.StreamURL(t.Context()); err != nil {
		t.Fatal(err)
	}
	// 先替换未打开的相机输入，再请求媒体。模拟 H.265 + PCMA，无需厂商账户。
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		ff := exec.CommandContext(r.Context(), "ffmpeg", "-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=160x120:rate=12",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=8000", "-t", "6", "-g", "12", "-c:v", "libx265",
			"-x265-params", "pools=1:frame-threads=1:log-level=error", "-preset", "ultrafast", "-tune", "zerolatency", "-c:a", "pcm_alaw",
			"-flush_packets", "1", "-f", "nut", "-write_index", "0", "pipe:1")
		ff.Stdout = relayHTTPWriter{w, http.NewResponseController(w)}
		_ = ff.Run()
	}))
	defer source.Close()
	if err := client.EnsureStream(t.Context(), "synthetic", source.URL); err != nil {
		t.Fatal(err)
	}
	probe, err := client.HTTP.Get(client.BaseURL + "/api/streams?video=h264&audio=opus&src=" + url.QueryEscape(adapter.PreviewStreamName()))
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Body.Close()
	var stream struct{ Producers []struct{ Medias []string } }
	if probe.StatusCode != 200 || json.NewDecoder(probe.Body).Decode(&stream) != nil || len(stream.Producers) == 0 {
		t.Fatalf("media probe failed (%d)", probe.StatusCode)
	}
	medias := strings.ToUpper(strings.Join(stream.Producers[0].Medias, " "))
	if !strings.Contains(medias, "H264") || !strings.Contains(medias, "OPUS") {
		t.Fatalf("unexpected preview codecs %s", medias)
	}
}

func TestRelayTalkGo2RTCIntegration(t *testing.T) {
	client := localMediaTestServer(t)
	camera, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer camera.Close()
	received := make(chan []byte, 1)
	go func() {
		for {
			conn, err := camera.Accept()
			if err != nil {
				return
			}
			go handleTestTalkConnection(conn, received)
		}
	}()
	if err := client.EnsureStream(t.Context(), "talk", "rtsp://"+camera.Addr().String()+"/live"); err != nil {
		t.Fatal(err)
	}
	relay := NewRelayTalk(client, "talk")
	if err := relay.Talk(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	defer relay.Talk(context.Background(), false)
	for i := 0; i < 10; i++ {
		if err := relay.WriteTalkAudio(t.Context(), bytes.Repeat([]byte{0xaa}, 1024)); err != nil {
			t.Fatal(err)
		}
		select {
		case payload := <-received:
			if !bytes.Equal(payload, bytes.Repeat([]byte{0x80}, len(payload))) {
				t.Fatal("unexpected PCMU RTP payload")
			}
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("no audio received over RTSP backchannel")
}

func handleTestTalkConnection(conn net.Conn, received chan<- []byte) {
	handleTalkCodec(conn, received, 0)
}

func handleTalkCodec(conn net.Conn, received chan<- []byte, payload byte) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	reader := bufio.NewReader(conn)
	rtsp := textproto.NewReader(reader)
	for {
		marker, err := reader.Peek(1)
		if err != nil {
			return
		}
		if marker[0] == '$' {
			var header [4]byte
			if _, err := io.ReadFull(reader, header[:]); err != nil {
				return
			}
			packet := make([]byte, int(binary.BigEndian.Uint16(header[2:])))
			if _, err := io.ReadFull(reader, packet); err != nil {
				return
			}
			if len(packet) > 12 && packet[1]&0x7f == payload {
				select {
				case received <- packet[12:]:
				default:
				}
			}
			continue
		}
		request, err := rtsp.ReadLine()
		if err != nil {
			return
		}
		headers, err := rtsp.ReadMIMEHeader()
		if err != nil {
			return
		}
		method, _, _ := strings.Cut(request, " ")
		response := "RTSP/1.0 200 OK\r\nCSeq: " + headers.Get("CSeq") + "\r\n"
		var body string
		switch method {
		case "DESCRIBE":
			body = "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=Test\r\nt=0 0\r\nm=audio 0 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=sendonly\r\na=control:trackID=1\r\n"
			if payload == 8 {
				body = strings.NewReplacer("RTP/AVP 0", "RTP/AVP 8", "rtpmap:0 PCMU", "rtpmap:8 PCMA").Replace(body)
			}
			response += "Content-Type: application/sdp\r\n"
		case "SETUP":
			response += "Session: 1234\r\nTransport: " + headers.Get("Transport") + "\r\n"
		case "PLAY":
			response += "Session: 1234\r\n"
		case "TEARDOWN":
			return
		}
		if _, err := fmt.Fprintf(conn, "%sContent-Length: %d\r\n\r\n%s", response, len(body), body); err != nil {
			return
		}
	}
}
