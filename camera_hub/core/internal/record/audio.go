package record

import (
	"bytes"
	"io"
	"os"

	"github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
)

const (
	audioUnknown = "暂时无法确认录像音轨"
	audioMissing = "录像未检测到音轨，请检查摄像头和所选码流"
	audioShort   = "事件录像音轨明显短于画面，请检查音频是否中断"
)

// 同一 FFmpeg 进程只映射一次音轨。仅检查首个分片的初始化信息，不扫描录像库。
// 有音轨并不保证每个分片都有声音，音画同步仍需独立验证。
func recordingAudioWarning(dir, name string) string {
	return inspectAudio(dir, name, false)
}

func archiveAudioWarning(dir, name string) string {
	return inspectAudio(dir, name, true)
}

func inspectAudio(dir, name string, archived bool) string {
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
	if archived {
		return inspectArchiveTracks(f)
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

// 合并后的事件录像是普通 MP4。视频样本表可能很大，只读取媒体头，
// 不解码样本、不遍历录像库；时长不能证明响度或同步。
func inspectArchiveTracks(f io.ReadSeeker) string {
	tracks, err := mp4.ExtractBox(f, nil, mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia()})
	if err != nil || len(tracks) == 0 {
		return audioUnknown
	}
	var video, audio float64
	for _, track := range tracks {
		headers, err := mp4.ExtractBoxesWithPayload(f, track, []mp4.BoxPath{{mp4.BoxTypeHdlr()}, {mp4.BoxTypeMdhd()}})
		if err != nil {
			return audioUnknown
		}
		var kind string
		var seconds float64
		for _, header := range headers {
			switch v := header.Payload.(type) {
			case *mp4.Hdlr:
				kind = string(v.HandlerType[:])
			case *mp4.Mdhd:
				if v.Timescale == 0 {
					return audioUnknown
				}
				seconds = float64(v.GetDuration()) / float64(v.Timescale)
			}
		}
		switch kind {
		case "vide":
			video = max(video, seconds)
		case "soun":
			audio = max(audio, seconds)
		}
	}
	if video == 0 {
		return audioUnknown
	}
	if audio == 0 {
		return audioMissing
	}
	if video-audio > 1 {
		return audioShort
	}
	return ""
}
