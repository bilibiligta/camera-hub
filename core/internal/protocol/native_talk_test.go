package protocol

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"camera-hub/internal/model"
	"github.com/pion/rtp"
)

func TestNativeRTSPBackchannel(t *testing.T) {
	for _, p := range []model.Protocol{model.ProtocolRTSP, model.ProtocolONVIF} {
		t.Run(string(p), func(t *testing.T) {
			camera, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer camera.Close()
			got := make(chan []byte, 2)
			go func() {
				if c, err := camera.Accept(); err == nil {
					handleTestTalkConnection(c, got)
				}
			}()
			src := (&url.URL{Scheme: "rtsp", Host: camera.Addr().String(), Path: "/cam"}).String()
			cfg := model.DeviceConfig{ID: "cam", Enabled: true, Protocol: p, RTSPURL: src}
			if p == model.ProtocolONVIF {
				cfg.ONVIFVideo = "rtsp"
			}
			a, err := NewAdapter(cfg, loopbackClient(t), nil, model.TranscodeConfig{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer a.(Closer).Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			err = a.Talk(ctx, true)
			cancel()
			if err != nil {
				t.Fatal("backchannel unavailable", err)
			}
			samples := bytes.Repeat([]byte{0xaa}, 160)
			if err := a.(TalkAudioWriter).WriteTalkAudio(t.Context(), samples); err != nil {
				t.Fatal(err)
			}
			select {
			case data := <-got:
				if !bytes.Equal(data, bytes.Repeat([]byte{0x80}, 160)) {
					t.Fatal("wrong PCMU conversion")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("no RTSP audio returned")
			}
			if err := a.Talk(ctx, false); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(a.(TalkAudioWriter).WriteTalkAudio(t.Context(), samples), model.ErrDisabled) {
				t.Fatal("talk outlived stop")
			}
		})
	}
}

func TestNativeMultitrans(t *testing.T) {
	exerciseMultitrans(t, false, false)
}

func TestMultitransTalkAcceptance(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"error_code":0}`, true},
		{`{"type":"response","seq":0,"params":{"error_code":0}}`, true},
		{`{"type":"response","seq":0,"error_code":-1,"params":{"error_code":0}}`, false},
		{`{"type":"response","seq":0,"error_code":0,"params":{"error_code":-1}}`, false},
		{`{"type":"notification","seq":0,"params":{"error_code":0}}`, false},
		{`{"type":"response","seq":1,"params":{"error_code":0}}`, false},
		{`{"params":{"error_code":0}}`, false},
		{`{"other":{"error_code":0}}`, false},
		{`{"error_code":"0"}`, false},
		{`{}`, false},
	} {
		if multitransTalkAccepted([]byte(tc.body)) != tc.ok {
			t.Error("unexpected talk response verdict")
		}
	}
}

func exerciseMultitrans(t *testing.T, direct, denied bool) {
	server, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	samples := bytes.Repeat([]byte{0x55}, 160)
	if direct {
		samples = bytes.Repeat([]byte{0xd5}, 320)
	}
	result := make(chan bool, 1)
	closed := make(chan bool, 1)
	go func() {
		c, err := server.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(4 * time.Second))
		b := bufio.NewReader(c)
		reader := textproto.NewReader(b)
		for i, method := range []string{"MULTITRANS", "MULTITRANS"} {
			line, err := reader.ReadLine()
			if err != nil || !strings.HasPrefix(line, method+" ") || !strings.Contains(line, "/multitrans") {
				return
			}
			headers, err := reader.ReadMIMEHeader()
			if err != nil || strings.Contains(line, "@") || headers.Get("Authorization") != "" {
				return
			}
			var response string
			if i == 0 && headers.Get("X-Client-UUID") == "" {
				return
			}
			if i == 1 {
				size, _ := strconv.Atoi(headers.Get("Content-Length"))
				if size <= 0 || size > 1024 || headers.Get("Session") != "123" {
					return
				}
				body := make([]byte, size)
				if _, err := io.ReadFull(b, body); err != nil || !bytes.Contains(body, []byte("full_duplex")) {
					return
				}
				response = `{"error_code": 0}`
				if direct {
					response = `{"type":"response","seq":0,"params":{"error_code":0}}`
				}
				if denied {
					response = "{\"code\":1,\"message\":\"private-marker\"}"
				}
			}
			_, _ = fmt.Fprintf(c, "RTSP/1.0 200 OK\r\nCSeq: %s\r\nSession: 123\r\nContent-Length: %d\r\n\r\n%s", headers.Get("CSeq"), len(response), response)
		}
		defer func() {
			_, err := b.ReadByte()
			closed <- errors.Is(err, io.EOF)
		}()
		if denied {
			return
		}
		var head [4]byte
		if _, err := io.ReadFull(b, head[:]); err != nil || head[0] != '$' || head[1] != 1 {
			return
		}
		data := make([]byte, int(head[2])*256+int(head[3]))
		var pkt rtp.Packet
		if _, err := io.ReadFull(b, data); err != nil || pkt.Unmarshal(data) != nil {
			return
		}
		result <- pkt.PayloadType == 8 && bytes.Equal(pkt.Payload, samples)
	}()
	cfg := model.DeviceConfig{ID: "cam", Enabled: true, Protocol: model.ProtocolRTSP, TalkProtocol: model.TalkProtocolMultitrans,
		RTSPURL: (&url.URL{Scheme: "rtsp", Host: server.Addr().String(), Path: "/camera"}).String()}
	var a Adapter
	if direct {
		relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("unexpected MULTITRANS relay request")
			w.WriteHeader(http.StatusBadRequest)
		}))
		defer relay.Close()
		a = NewRTSPAdapter(cfg, &Go2RTCClient{HTTP: loopbackClient(t), BaseURL: relay.URL})
	} else {
		a, err = NewAdapter(cfg, loopbackClient(t), nil, model.TranscodeConfig{}, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer a.(Closer).Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	err = a.Talk(ctx, true)
	writer := a.(TalkAudioWriter)
	if denied {
		if !errors.Is(err, model.ErrUnsupported) || strings.Contains(err.Error(), "private-marker") {
			t.Fatal("unexpected rejection or device response leaked")
		}
	} else {
		if err != nil {
			t.Fatal("MULTITRANS start failed")
		}
		if err := writer.WriteTalkAudio(ctx, samples); err != nil {
			t.Fatal("MULTITRANS write failed")
		}
		select {
		case ok := <-result:
			if !ok {
				t.Fatal("wrong MULTITRANS payload")
			}
		case <-ctx.Done():
			t.Fatal("no MULTITRANS packet")
		}
		if err := a.Talk(ctx, false); err != nil {
			t.Fatal("MULTITRANS stop failed")
		}
	}
	if !errors.Is(writer.WriteTalkAudio(ctx, samples), model.ErrDisabled) {
		t.Fatal("write accepted after teardown")
	}
	select {
	case ok := <-closed:
		if !ok {
			t.Fatal("unexpected bytes after close")
		}
	case <-ctx.Done():
		t.Fatal("connection leaked")
	}
}
