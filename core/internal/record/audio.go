package record

import (
	"bytes"
	"io"
	"os"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
)

const (
	audioUnknown = "暂时无法确认录像音轨"
	audioMissing = "录像未检测到音轨，请检查摄像头和所选码流"
)

// 同一 FFmpeg 进程只映射一次音轨。仅检查首个分片的初始化信息，不扫描录像库。
// 有音轨并不保证每个分片都有声音，音画同步仍需独立验证。
func recordingAudioWarning(dir, name string) string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return audioUnknown
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return audioUnknown
	}
	f, err := root.Open(name)
	if err != nil {
		return audioUnknown
	}
	defer f.Close()
	if actual, err := f.Stat(); err != nil || !os.SameFile(info, actual) {
		return audioUnknown
	}
	header, err := io.ReadAll(io.LimitReader(f, 64<<10))
	var init fmp4.Init
	if err != nil || init.Unmarshal(bytes.NewReader(header)) != nil {
		return audioUnknown
	}
	for _, track := range init.Tracks {
		if track.Codec == nil {
			return audioUnknown
		}
		if !track.Codec.IsVideo() {
			return ""
		}
	}
	return audioMissing
}
