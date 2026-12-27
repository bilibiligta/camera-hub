package sip

import (
	"net"
	"testing"
)

func TestVoiceSDPRequiresPCMAReceiver(t *testing.T) {
	for _, tc := range []struct {
		media string
		ok    bool
	}{
		{"RTP/AVP 8", true},
		{"RTP/AVP 0 8\r\na=rtpmap:0 PCMU/8000\r\na=rtpmap:8 PCMA/8000/1\r\na=recvonly", true},
		{"RTP/AVP 0", false},
		{"RTP/AVP 8\r\na=rtpmap:8 PCMU/8000", false},
		{"RTP/AVP 8\r\na=rtpmap:8 PCMA/16000", false},
		{"TCP/RTP/AVP 8", false},
		{"RTP/AVP 8\r\na=inactive", false},
		{"RTP/AVP 8\r\na=sendonly", false},
		{"RTP/AVP 8\r\nc=IN IP4 0.0.0.0", false},
	} {
		_, _, ok := sdpAudioAddress([]byte("v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio 9000 " + tc.media + "\r\n"))
		if ok != tc.ok {
			t.Errorf("unexpected PCMA compatibility for %q", tc.media)
		}
	}
}

func TestTalkReportsClosedSocket(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	session := &talkSession{conn: conn, target: conn.LocalAddr().(*net.UDPAddr)}
	conn.Close()
	s := &Server{talks: map[string]*talkSession{"camera": session}}
	if err := s.WriteTalkAudio("camera", make([]byte, 160)); err == nil || session.packets != 0 {
		t.Fatal("closed RTP socket reported success")
	}
}
