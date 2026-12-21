package gb28181

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestAudioPayload(t *testing.T) {
	kind, a := audioPayload("g711u", []byte{0xff, 0x7f, 0x80, 0x00}, nil)
	if kind != tsPCMA || !bytes.Equal(a, []byte{0xd5, 0x55, 0xaa, 0x2a}) {
		t.Fatal("G.711 μ-law 转 A-law 的静音或峰值错误")
	}
	// AAC-LC, 44.1 kHz, 双声道。每个原始音频包需要独立 ADTS 帧头。
	raw := bytes.Repeat([]byte{0x4a}, 273)
	kind, a = audioPayload("aac", raw, []byte{0x12, 0x10})
	if kind != tsAAC || len(a) != len(raw)+7 || !bytes.Equal(a[:4], []byte{0xff, 0xf1, 0x50, 0x80}) || !bytes.Equal(a[7:], raw) {
		t.Fatal("AAC ADTS 封装错误")
	}
	if n := int(a[3]&3)<<11 | int(a[4])<<3 | int(a[5]>>5); n != len(a) {
		t.Fatal("AAC ADTS 帧长度不正确")
	}
	for _, bad := range [][]byte{nil, {0}, {0, 0}, {0x17, 0x90}} {
		if kind, data := audioPayload("aac", raw, bad); kind != 0 || data != nil {
			t.Fatal("音频配置无效时不应发布 AAC")
		}
	}
}

func TestVideoPESBoundaries(t *testing.T) {
	// 第一包容纳 162 字节视频，其后每包 184。覆盖一字节填充、连续计数
	// 回绕，以及实际高清关键帧超过 PES 长度上限的情形。
	for _, n := range []int{1, 161, 162, 163, 344, 345, 346, 347, 65527, 65528, 300000} {
		m := tsMux{videoType: tsHEVC, audioType: tsAAC}
		video := bytes.Repeat([]byte{0xab}, n)
		out := m.packetize(mediaFrame{data: video, pts: 1<<33 + 3600, key: true})
		if len(out)%tsSize != 0 || len(out) < 3*tsSize || !bytes.Contains(out[tsSize:2*tsSize], []byte{tsHEVC, 0xe1, 1, 0xf0, 0, tsAAC, 0xe1, 2, 0xf0, 0}) {
			t.Fatalf("帧长 %d 的 TS 尺寸或 PMT 错误", n)
		}
		var pes []byte
		for off := 2 * tsSize; off < len(out); off += tsSize {
			pkt := out[off : off+tsSize]
			if pkt[0] != 0x47 || binary.BigEndian.Uint16(pkt[1:3])&0x1fff != pidVideo || int(pkt[3]&15) != (off/tsSize-2)&15 || (pkt[1]&0x40 != 0) != (off == 2*tsSize) {
				t.Fatalf("帧长 %d 的包头或连续计数错误", n)
			}
			i := 4
			if pkt[3]&0x20 != 0 {
				i += 1 + int(pkt[4])
			}
			pes = append(pes, pkt[i:]...)
		}
		if len(pes) != n+14 || !bytes.Equal(pes[14:], video) {
			t.Fatalf("帧长 %d 的 PES 载荷损坏", n)
		}
		want := n + 8
		if want > 65535 {
			want = 0
		}
		if int(binary.BigEndian.Uint16(pes[4:])) != want {
			t.Fatalf("帧长 %d 的 PES 长度不正确", n)
		}
	}
}
