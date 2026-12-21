package protocol

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"

	"camera-hub/internal/model"
)

// 仅根据返回的发送轨道选择对讲编码，不使用预览音轨或响应中的设备地址。
func (t *RelayTalk) backchannelCodec(ctx context.Context) (string, error) {
	endpoint := strings.TrimRight(t.client.BaseURL, "/") + "/api/streams?audio&src=" + url.QueryEscape(t.streamID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", model.ErrUnsupported
	}
	client := *t.client.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", model.ErrUnsupported
	}
	defer resp.Body.Close()
	var stream struct {
		Producers []struct{ Medias []string }
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&stream) != nil {
		return "", model.ErrUnsupported
	}
	for _, producer := range stream.Producers {
		for _, media := range producer.Medias {
			fields := strings.Split(strings.ToLower(media), ",")
			if len(fields) < 3 || strings.TrimSpace(fields[0]) != "audio" || strings.TrimSpace(fields[1]) != "sendonly" {
				continue
			}
			for _, format := range fields[2:] {
				switch strings.TrimSpace(format) {
				case "pcmu/8000", "pcmu/8000/1":
					if !t.xiaomi {
						return "", nil
					}
				case "pcma/8000", "pcma/8000/1":
					return "pcma/8000", nil
				case "pcma/16000", "pcma/16000/1":
					return "pcma/16000", nil
				case "opus/48000", "opus/48000/2":
					return "opus/48000/2", nil
				}
			}
		}
	}
	return "", model.ErrUnsupported
}

// 流式 WAV 使用未知长度。go2rtc 根据 RIFF 头识别 G.711 A-law，按 40 ms 读取。
func alawWAVHeader() []byte {
	h := make([]byte, 44)
	copy(h, "RIFF")
	binary.LittleEndian.PutUint32(h[4:], 0xffffffff)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 6)
	binary.LittleEndian.PutUint16(h[22:], 1)
	binary.LittleEndian.PutUint32(h[24:], 8000)
	binary.LittleEndian.PutUint32(h[28:], 8000)
	binary.LittleEndian.PutUint16(h[32:], 1)
	binary.LittleEndian.PutUint16(h[34:], 8)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], 0xffffffff)
	return h
}

// 仅保留可执行程序和动态库查找所需的环境，禁止继承平台凭据及 FFREPORT。
func xiaomiEncoderEnv() []string {
	env := []string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

// 新机型要求 Opus 或 16 kHz PCMA。仅使用固定的本地命令行与匿名管道，
// 设备地址、凭据和麦克风内容都不会写入磁盘或进程参数。
func (s *relaySession) xiaomiEncoderCommand() *exec.Cmd {
	args := []string{"-nostdin", "-v", "error", "-f", "alaw", "-ar", "8000", "-ac", "1", "-probesize", "32", "-analyzeduration", "1", "-i", "pipe:0", "-vn"}
	if s.codec == "opus/48000/2" {
		args = append(args, "-c:a", "libopus", "-ar", "48000", "-ac", "2", "-application", "lowdelay", "-frame_duration", "20")
	} else {
		args = append(args, "-c:a", "pcm_alaw", "-ar", "16000", "-ac", "1")
	}
	args = append(args, "-flush_packets", "1", "-f", "nut", "-write_index", "0", "pipe:1")
	cmd := exec.CommandContext(s.ctx, "ffmpeg", args...)
	cmd.Env = xiaomiEncoderEnv()
	return cmd
}

func (s *relaySession) startXiaomiEncoder(output io.Writer) (io.Writer, func(), error) {
	cmd := s.xiaomiEncoderCommand()
	cmd.Stdout = output
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		s.cancel()
		close(done)
	}()
	release := func() {
		s.cancel()
		_ = in.Close()
		<-done
	}
	// 先提供短暂的静音，令 FFmpeg 在上传麦克风帧前就能写出协商所需的 NUT 头。
	if _, err := in.Write(bytes.Repeat([]byte{0xd5}, 1024)); err != nil {
		release()
		return nil, nil, err
	}
	return in, release, nil
}
