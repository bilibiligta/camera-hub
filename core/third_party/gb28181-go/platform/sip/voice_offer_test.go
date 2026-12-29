package sip

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestVoiceOfferCompatibility(t *testing.T) {
	for _, tc := range []struct {
		media, codec, reason string
		pt                   uint8
	}{
		{"8000 RTP/AVP 0 8", "PCMA", "", 8},
		{"8000 RTP/AVP 0", "PCMU", "", 0},
		{"8000 RTP/AVP 110\r\na=rtpmap:110 pcmu/8000/1", "PCMU", "", 110},
		{"9 TCP/RTP/AVP 8\r\na=setup:actpass", "PCMA", "", 8},
		{"8000 RTP/AVP 0\r\na=rtpmap:0 PCMA/8000", "", "编码", 0},
		{"8000 RTP/AVP 111\r\na=rtpmap:111 PCMA/16000", "", "编码", 0},
		{"8000 RTP/AVP 111\r\na=rtpmap:111 PCMA/8000/2", "", "编码", 0},
		{"8000 RTP/AVP 8\r\na=sendonly", "PCMA", "", 8},
		{"8000 RTP/AVP 8\r\na=inactive", "", "方向", 0},
		{"8000 RTP/SAVP 8", "", "传输", 0},
		{"8000 TCP/RTP/AVP 0", "", "角色", 0},
		{"0 RTP/AVP 8", "", "端口", 0},
		{"65536 RTP/AVP 8", "", "端口", 0},
		{"8000 RTP/AVP 8\r\nc=IN IP4 private-marker", "", "地址", 0},
	} {
		o, detail := parseVoiceOffer("v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio "+tc.media+"\r\n", true)
		if o.codec != tc.codec || o.pt != tc.pt || !strings.Contains(detail, tc.reason) || strings.Contains(detail, "private-marker") || (tc.reason == "") != (detail == "") {
			t.Errorf("wrong codec or reason for %q", tc.media)
		}
	}
}

func TestVoiceTCPWaitIsCancelable(t *testing.T) {
	socket := &voiceSocket{offer: voiceOffer{transport: "TCP/RTP/AVP", host: "127.0.0.1", port: 9, setup: "active"}}
	if reason := socket.bind("127.0.0.1:1234"); reason != "" {
		t.Fatal(reason)
	}
	defer socket.close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan bool, 1)
	go func() { done <- socket.connect(ctx) }()
	cancel()
	select {
	case connected := <-done:
		if connected {
			t.Fatal("reported TCP ready without a peer")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled broadcast retained listener")
	}
}
