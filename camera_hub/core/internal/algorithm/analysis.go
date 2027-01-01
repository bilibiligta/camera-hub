package algorithm

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"camera-hub/internal/model"
)

const (
	analysisRegistrationTimeout = 16 * time.Second
	analysisFrameTimeout        = 20 * time.Second
)

// 只解码本地中继的 160×90 灰度帧或 8 kHz 单声道 PCM，不保存画面或音频。
func runAnalysis(ctx context.Context, adapter Source, relay Relay, id string, cfg model.AlgorithmConfig, out chan<- model.Event, samples ...func(string)) {
	if ctx.Err() != nil {
		return
	}
	if mask := visionMask(cfg.Model); mask != 0 {
		// 服务未就绪时不为不可用的模型启动 FFmpeg，基础帧差仍可独立工作。
		selected := model.AlgorithmModels(cfg)
		if !slices.Contains(selected, "local-motion") {
			available := VisionAvailable(ctx)
			if !slices.ContainsFunc(selected, func(name string) bool { return available[name] }) {
				return
			}
		}
	}
	registration, stopRegistration := context.WithTimeout(ctx, analysisRegistrationTimeout)
	var src string
	var err error
	localID := id
	if native, ok := adapter.(localProvider); ok {
		src, err = native.MediaInput(registration, "main")
		if err == nil {
			u, parseErr := url.Parse(src)
			if parseErr != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
				stopRegistration()
				return
			}
			localID = strings.TrimPrefix(u.Path, "/")
		}
	} else if relay != nil {
		src, err = relay.RelayURL(id)
		if err == nil {
			register := adapter.StreamURL
			if raw, ok := adapter.(interface {
				RawStreamURL(context.Context) (string, error)
			}); ok {
				register = raw.RawStreamURL
			}
			_, err = register(registration)
		}
	}
	expired := registration.Err() != nil
	stopRegistration()
	if err != nil || expired || ctx.Err() != nil {
		return
	}
	args, err := analysisArgs(src, localID, cfg.Model)
	if err != nil {
		return
	}
	process, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(process, "ffmpeg", args...)
	cmd.Env = analysisEnv()
	rd, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err = cmd.Start(); err != nil {
		rd.Close()
		return
	}
	_ = analyze(process, rd, id, cfg, out, cancel, samples...)
	cancel()
	_ = rd.Close()
	_ = cmd.Wait()
}

// 子进程无需访问平台令牌、设备配置或 FFREPORT 指定的日志目录。
func analysisEnv() []string {
	env := []string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func analysisArgs(src, id, detector string) ([]string, error) {
	u, err := url.Parse(src)
	if err != nil || u.Scheme != "rtsp" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Path != "/"+id || !deviceIDPattern.MatchString(id) {
		return nil, model.ErrUnsupported
	}
	args := []string{"-nostdin", "-loglevel", "error", "-filter_threads", "1", "-rtsp_transport", "tcp", "-timeout", "15000000", "-fflags", "+discardcorrupt", "-threads", "1", "-allowed_media_types"}
	if visionMask(detector) != 0 {
		// 只有移动检测使用全部 2 fps。纯视觉任务在缩放前保留原来的偶数帧，
		// 避免转换及跨进程复制随后会丢弃的 BGR 数据。
		sampling := "fps=2,"
		if !slices.Contains(strings.Split(detector, ","), "local-motion") {
			sampling += "framestep=2,"
		}
		return append(args, "video", "-i", src, "-map", "0:v:0", "-an", "-vf",
			sampling+"scale=640:360:force_original_aspect_ratio=decrease,pad=640:360:(ow-iw)/2:(oh-ih)/2,format=bgr24",
			"-threads", "1", "-f", "rawvideo", "pipe:1"), nil
	}
	switch detector {
	case "local-motion":
		return append(args, "video", "-i", src, "-map", "0:v:0", "-an", "-vf", "fps=2,scale=160:90,format=gray", "-threads", "1", "-f", "rawvideo", "pipe:1"), nil
	case "local-cry":
		return append(args, "audio", "-i", src, "-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-f", "s16le", "pipe:1"), nil
	case "local-sound":
		return append(args, "audio", "-i", src, "-map", "0:a:0", "-vn", "-ac", "1", "-ar", "8000", "-f", "s16le", "pipe:1"), nil
	default:
		return nil, model.ErrUnsupported
	}
}

func analyze(ctx context.Context, rd io.Reader, id string, cfg model.AlgorithmConfig, out chan<- model.Event, onStall func(), samples ...func(string)) error {
	if mask := visionMask(cfg.Model); mask != 0 {
		return analyzeVision(ctx, rd, id, cfg, mask, out, onStall, samples...)
	}
	var kind model.EventType
	var size int
	switch cfg.Model {
	case "local-motion":
		size, kind = 160*90, model.EventMotion
	case "local-sound":
		size, kind = 8000, model.EventSound
	case "local-cry":
		size, kind = 31200, model.EventBabyCry
	default:
		return model.ErrUnsupported
	}
	threshold := model.NormalizeAlgorithm(cfg).Confidence
	if math.IsNaN(threshold) {
		return model.ErrUnsupported
	}
	// RTSP 保活或残缺的数据包不会触发网络超时。若 FFmpeg 一直没有
	// 交付完整样本，结束本轮，让调度器按原来的退避间隔重新注册取流。
	var timer *time.Timer
	if onStall != nil {
		timer = time.AfterFunc(analysisFrameTimeout, onStall)
		defer timer.Stop()
	}
	current := make([]byte, size)
	var previous []byte
	var last time.Time
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.ReadFull(rd, current); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if timer != nil && !timer.Reset(analysisFrameTimeout) {
			return context.DeadlineExceeded
		}
		score := 0.0
		switch kind {
		case model.EventMotion:
			if previous == nil {
				previous = current
				current = make([]byte, size)
				continue
			}
			changed := 0
			for i, v := range current {
				delta := int(v) - int(previous[i])
				if delta > 24 || delta < -24 {
					changed++
				}
			}
			score = math.Min(1, float64(changed)/(0.2*float64(size)))
			previous, current = current, previous
		case model.EventBabyCry:
			var err error
			score, err = cryScore(ctx, current)
			if err != nil {
				return err
			}
		case model.EventSound:
			var sum float64
			for i := 0; i < size; i += 2 {
				x := float64(int16(binary.LittleEndian.Uint16(current[i:]))) / 32768
				sum += x * x
			}
			score = math.Min(1, math.Sqrt(sum/float64(size/2))*5)
		}
		for _, report := range samples {
			report(cfg.Model)
		}
		if score < threshold || time.Since(last) < CooldownWindow() {
			continue
		}
		last = time.Now()
		select {
		case out <- model.Event{DeviceID: id, Timestamp: last, Type: kind, Data: map[string]any{"detector": cfg.Model, "score": score}}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func CryAvailable() bool {
	path := os.Getenv("CAMERA_HUB_CRY_SOCKET")
	if path == "" {
		return false
	}
	// A crashed worker can leave a socket file behind.
	c, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func cryScore(ctx context.Context, pcm []byte) (float64, error) {
	if len(pcm) != 31200 {
		return 0, model.ErrUnsupported
	}
	deadline := time.Now().Add(3 * time.Second)
	d := net.Dialer{Deadline: deadline}
	conn, err := d.DialContext(ctx, "unix", os.Getenv("CAMERA_HUB_CRY_SOCKET"))
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err = conn.SetDeadline(deadline); err != nil {
		return 0, err
	}
	if _, err = conn.Write(pcm); err != nil {
		return 0, err
	}
	var score float32
	if err = binary.Read(conn, binary.LittleEndian, &score); err != nil {
		return 0, err
	}
	if !(score >= 0 && score <= 1) {
		return 0, model.ErrUnsupported
	}
	return float64(score), nil
}
