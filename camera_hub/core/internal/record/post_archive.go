package record

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var errPostArchive = errors.New("事件录像封口异常，请检查存储空间和关键帧间隔")

// FFmpeg 的 segment_time 按下一关键帧切分。按每个实际起点重算上限，
// 不使用固定提前量，也不在告警前打开来源。
type postArchive struct {
	dir, tmp string
	cleanup  func()
	origin   time.Time
	parts    []cachePart
	failed   bool
}

func newPostArchive(dir string) (*postArchive, error) {
	tmp, cleanup, err := newEventDir(dir)
	if err != nil {
		return nil, err
	}
	// 与可丢弃的预录缓存区别。异常退出时，清理器不得删除尚未发布的录像。
	if err := os.WriteFile(filepath.Join(tmp, postMarker), nil, 0600); err != nil {
		cleanup()
		return nil, err
	}
	return &postArchive{dir: dir, tmp: tmp, cleanup: cleanup}, nil
}

func postArgs(args []string) []string {
	// 仅事后长分片无需预览级延迟。音频包成批到达时，1.5 秒内强制
	// 写出视频会让前一段的 AAC 跟进下一段。保留 FFmpeg 有界的 10 秒交织窗口。
	if i := slices.Index(args, "-max_interleave_delta"); i >= 0 {
		args[i+1] = "10000000"
		// HTTP TS 源批量到达的 AAC PES 可落后视频 12–14 秒。默认 10 秒
		// 会被解复用器当作时钟跳变，错移两轨。只对带音频的长事件扩至
		// 19 秒，仍由 FFmpeg 修正 20 秒级跳变，不影响 RTSP 与普通录像。
		if input := slices.Index(args, "-i"); input >= 0 && input+1 < len(args) {
			src := args[input+1]
			if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
				args = slices.Insert(args, input, "-dts_delta_threshold", "19")
			}
		}
	}
	// stdout 仍用于视频帧进度。stderr 只输出已封口清单，禁用诊断文本。
	// B 帧的解码时间可能为负。不要让分片器把首段整体后移并虚增 CSV 时长。
	return append(args[:len(args)-1], "-loglevel", "quiet", "-avoid_negative_ts", "disabled", "-segment_list", "pipe:2", "-segment_list_type", "csv", "part%09d.mp4")
}

func (p *postArchive) collect(manifest io.Reader) error {
	scan := bufio.NewScanner(manifest)
	var last time.Duration
	for scan.Scan() {
		part, ok := parsePart(scan.Text())
		if !ok || part.to <= last || part.to-part.from > maxEventClip {
			return errPostArchive
		}
		if p.origin.IsZero() {
			p.origin = time.Now().Add(-part.to)
		}
		last = part.to
		if len(p.parts) > 0 && part.to-p.parts[0].from > maxEventClip {
			if err := p.flush(); err != nil {
				p.parts = append(p.parts, part)
				p.failed = true
				return err
			}
		}
		p.parts = append(p.parts, part)
		if part.to-p.parts[0].from == maxEventClip {
			if err := p.flush(); err != nil {
				p.failed = true
				return err
			}
		}
	}
	return scan.Err()
}

func (p *postArchive) move(name string, stamp time.Time) error {
	path := filepath.Join(p.tmp, name)
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return errPostArchive
	}
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	dst := stamp.Format("20060102_150405") + "_" + rand.Text()[:12] + "_000000.mp4"
	return os.Rename(path, filepath.Join(p.dir, dst))
}

func (p *postArchive) flush() error {
	if len(p.parts) == 0 {
		return nil
	}
	from, to := p.parts[0].from, p.parts[len(p.parts)-1].to
	stamp := p.origin.Add(from)
	if len(p.parts) == 1 {
		if err := p.move(p.parts[0].name, stamp); err != nil {
			return err
		}
	} else {
		// 正常停止已取消采集上下文，封口使用 archiveWindow 的独立超时。
		if _, err := archiveWindow(context.Background(), p.tmp, p.dir, p.parts, from, to, stamp); err != nil {
			return err
		}
		// 已发布的批次即使清理失败也不能在关停时再次归档或回退。
		published := p.parts
		p.parts = nil
		for _, part := range published {
			if err := os.Remove(filepath.Join(p.tmp, part.name)); err != nil {
				return err
			}
		}
	}
	p.parts = nil
	InvalidateStorageUsage(p.dir, filepath.Dir(p.dir))
	return nil
}

func (p *postArchive) close() error {
	defer p.cleanup()
	err := errPostArchive
	if !p.failed {
		err = p.flush()
	}
	if err != nil {
		// 磁盘不足以合并时，保留原分片。改名不需要再复制媒体。
		for _, part := range p.parts {
			_ = p.move(part.name, p.origin.Add(part.from))
		}
	}
	files, readErr := os.ReadDir(p.tmp)
	if readErr != nil {
		return errPostArchive
	}
	for _, file := range files {
		if partName.MatchString(file.Name()) {
			// 强杀或异常清单：未确认封口的数据不公开，也不误删。
			return errPostArchive
		}
	}
	if os.Remove(filepath.Join(p.tmp, postMarker)) != nil {
		return errPostArchive
	}
	return err
}
