package gb28181

import (
	"encoding/binary"

	"github.com/mickeyzzc/gb28181-go/platform"
)

// go2rtc 的 HTTP 源能从 MPEG-TS 的 PMT 同时识别视频和声音。
// 时间戳沿用摄像头的 90kHz 时钟，G.711 A-law 使用 go2rtc 的 0x90 流类型。
const (
	tsSize   = 188
	pidPMT   = 0x100
	pidVideo = 0x101
	pidAudio = 0x102
	tsAVC    = 0x1b
	tsHEVC   = 0x24
	tsPCMA   = 0x90
	tsAAC    = 0x0f
)

type mediaFrame struct {
	data  []byte
	pts   int64
	key   bool
	audio bool
}

// 每条 HTTP 连接独立维护连续计数器，晚加入的客户端从完整表和关键帧起播。
type tsMux struct {
	tableCC, videoCC, audioCC byte
	videoType, audioType      byte
}

func (m *tsMux) tables() []byte {
	out := make([]byte, 0, 2*tsSize)
	// 单节目，program_number=1，PMT PID=0x100，PCR PID=0x101。
	out = appendTable(out, 0, m.tableCC, []byte{0, 0xb0, 0, 0, 1, 0xc1, 0, 0, 0, 1, 0xe1, 0})
	pmt := []byte{2, 0xb0, 0, 0, 1, 0xc1, 0, 0, 0xe1, 1, 0xf0, 0, m.videoType, 0xe1, 1, 0xf0, 0}
	if m.audioType != 0 {
		pmt = append(pmt, m.audioType, 0xe1, 2, 0xf0, 0)
	}
	out = appendTable(out, pidPMT, m.tableCC, pmt)
	m.tableCC++
	return out
}

func appendTable(dst []byte, pid uint16, cc byte, section []byte) []byte {
	section[2] = byte(len(section) - 3 + 4)
	crc := uint32(0xffffffff)
	for _, b := range section {
		crc ^= uint32(b) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	end := len(dst) + tsSize
	dst = append(dst, 0x47, 0x40|byte(pid>>8), byte(pid), 0x10|cc&15, 0)
	dst = append(dst, section...)
	dst = binary.BigEndian.AppendUint32(dst, crc)
	for len(dst) < end {
		dst = append(dst, 0xff)
	}
	return dst
}

// packetize 把一帧封成 PES，再分成 188 字节的 TS 包。每个视频帧都携带 PCR。
func (m *tsMux) packetize(f mediaFrame) []byte {
	pid, id, cc := uint16(pidVideo), byte(0xe0), &m.videoCC
	if f.audio {
		pid, id, cc = pidAudio, 0xc0, &m.audioCC
	}
	size := len(f.data) + 8
	if size > 65535 {
		size = 0 // 长视频 PES 以次帧的 payload_unit_start_indicator 为边界。
	}
	ts := uint64(f.pts)
	pes := []byte{0, 0, 1, id, byte(size >> 8), byte(size), 0x80, 0x80, 5,
		0x21 | byte(ts>>29)&0xe, byte(ts >> 22), byte(ts>>14) | 1, byte(ts >> 7), byte(ts<<1) | 1}
	data := f.data
	out := make([]byte, 0, ((len(data)+len(pes)+8+183)/184)*tsSize)
	if f.key {
		out = append(out, m.tables()...)
	}
	for first := true; first || len(data) > 0; first = false {
		start := len(out)
		out = append(out, make([]byte, tsSize)...)
		packet := out[start:]
		packet[0], packet[1], packet[2], packet[3] = 0x47, byte(pid>>8), byte(pid), 0x10|*cc&15
		*cc++
		if first {
			packet[1] |= 0x40
		}
		n := min(184, len(pes)+len(data))
		pcr := first && !f.audio
		if pcr {
			n = min(n, 176)
		}
		if n < 184 {
			packet[3] |= 0x20
			packet[4] = byte(183 - n)
			if n < 183 {
				i := 6
				if pcr {
					packet[5] = 0x10
					if f.key {
						packet[5] |= 0x40
					}
					binary.BigEndian.PutUint32(packet[6:], uint32(ts>>1))
					packet[10] = byte(ts<<7) | 0x7e
					i = 12
				}
				for ; i < tsSize-n; i++ {
					packet[i] = 0xff
				}
			}
		}
		payload := packet[tsSize-n:]
		if first {
			payload = payload[copy(payload, pes):]
			pes = nil
		}
		data = data[copy(payload, data):]
	}
	return out
}

func audioPayload(codec string, data, config []byte) (byte, []byte) {
	if len(data) == 0 || len(data) > 65527 {
		return 0, nil
	}
	switch codec {
	case platform.AudioCodecG711A:
		return tsPCMA, append([]byte(nil), data...)
	case platform.AudioCodecG711U:
		// go2rtc 的 TS 探测仅将 PCMA 声明为可播放的 G.711 音轨。
		encoded := make([]byte, len(data))
		for i, u := range data {
			encoded[i] = muToALaw(u)
		}
		return tsPCMA, encoded
	case platform.AudioCodecAAC:
		// PS 解复用器已去掉 ADTS，用 AudioSpecificConfig 还原。
		n := len(data) + 7
		if len(config) < 2 || n > 8191 {
			return 0, nil
		}
		profile := config[0] >> 3
		rate := (config[0]&7)<<1 | config[1]>>7
		ch := config[1] >> 3 & 15
		if profile == 0 || profile > 4 || rate > 12 || ch == 0 || ch > 7 {
			return 0, nil
		}
		header := []byte{0xff, 0xf1, (profile-1)<<6 | rate<<2 | ch>>2, ch<<6 | byte(n>>11), byte(n >> 3), byte(n<<5) | 0x1f, 0xfc}
		return tsAAC, append(header, data...)
	}
	return 0, nil
}

func muToALaw(u byte) byte {
	v := ^u
	linear := ((int(v&15)<<3)+132)<<(v>>4&7) - 132
	mask := byte(0xd5)
	if v&0x80 != 0 {
		mask = 0x55
		linear = max(linear-1, 0)
	}
	segment := byte(0)
	for level := linear >> 8; level > 0; level >>= 1 {
		segment++
	}
	return mask ^ (segment<<4 | byte(linear>>max(4, segment+3))&15)
}
