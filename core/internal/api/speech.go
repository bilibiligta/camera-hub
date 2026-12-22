package api

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

const maxSpeechBytes = 8 << 20

func (s *Server) handleSpeech(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	var body struct {
		Text  string
		Voice string
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if decodeJSON(r, &body) != nil {
		writeError(w, 400, errors.New("文字广播请求无效"))
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" || utf8.RuneCountInString(text) > 200 || strings.ContainsRune(text, 0) || (body.Voice != "cmn" && body.Voice != "en-us") {
		writeError(w, 400, errors.New("请输入 1 至 200 字并选择普通话或英语"))
		return
	}
	if !s.speaking.CompareAndSwap(false, true) {
		writeError(w, 429, errors.New("正在生成其他语音，请稍后重试"))
		return
	}
	defer s.speaking.Store(false)
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	wave, err := synthesize(ctx, body.Voice, text)
	if err != nil {
		writeError(w, 503, errors.New("本地语音合成失败，请缩短内容或检查主机是否安装 espeak-ng"))
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	_, _ = w.Write(wave)
}

func synthesize(ctx context.Context, voice, text string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "espeak-ng", "-v", voice, "-b", "1", "--stdin", "--stdout")
	cmd.Stdin = strings.NewReader(text)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	wave, err := io.ReadAll(io.LimitReader(out, maxSpeechBytes+1))
	if err != nil || len(wave) > maxSpeechBytes {
		_ = cmd.Process.Kill()
	}
	if waitErr := cmd.Wait(); waitErr != nil {
		return nil, waitErr
	}
	if err != nil {
		return nil, err
	}
	return finishWave(wave)
}

// eSpeak uses placeholder lengths on pipes. Browser decoders expect exact sizes.
func finishWave(wave []byte) ([]byte, error) {
	if len(wave) <= 44 || len(wave) > maxSpeechBytes || string(wave[:4]) != "RIFF" || string(wave[8:16]) != "WAVEfmt " || string(wave[36:40]) != "data" {
		return nil, errors.New("invalid speech audio")
	}
	binary.LittleEndian.PutUint32(wave[4:8], uint32(len(wave)-8))
	binary.LittleEndian.PutUint32(wave[40:44], uint32(len(wave)-44))
	return wave, nil
}
