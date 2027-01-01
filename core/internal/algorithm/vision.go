package algorithm

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"camera-hub/internal/model"

	"golang.org/x/sync/singleflight"
)

// IPC 的各位和结果顺序固定。协议不携带设备标识、登记对象或图像路径。
var visionNames = [...]string{"local-human", "local-face", "local-baby-cover"}

const visionFrameBytes = 640 * 360 * 3

func visionMask(names string) byte {
	var bits byte
	for _, name := range strings.Split(names, ",") {
		if i := slices.Index(visionNames[:], name); i >= 0 {
			bits |= 1 << i
		}
	}
	return bits
}

var visionHealth singleflight.Group

// VisionAvailable 只合并同一套接字上尚未完成的探测，不缓存已加载的模型。
func VisionAvailable(ctx context.Context) map[string]bool {
	result := make(map[string]bool)
	path := os.Getenv("CAMERA_HUB_VISION_SOCKET")
	if path == "" || ctx.Err() != nil {
		return result
	}
	// 任一设备停止分析或页面请求取消，不能中断其他调用方正在等待的探测。
	pending := visionHealth.DoChan(path, func() (any, error) {
		probe, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
		defer cancel()
		bits, _, err := visionRequest(probe, path, 0, nil)
		return bits, err
	})
	select {
	case <-ctx.Done():
		return result
	case reply := <-pending:
		if reply.Err != nil || ctx.Err() != nil {
			return result
		}
		bits := reply.Val.(byte)
		for i, name := range visionNames {
			result[name] = bits&(1<<i) != 0
		}
	}
	return result
}

func visionRequest(ctx context.Context, path string, mask byte, frame []byte) (byte, [3]float32, error) {
	var scores [3]float32
	if path == "" || mask > 7 || (mask != 0 && len(frame) != visionFrameBytes) || (mask == 0 && len(frame) != 0) {
		return 0, scores, model.ErrUnsupported
	}
	deadline := time.Now().Add(3 * time.Second)
	d := net.Dialer{Deadline: deadline}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return 0, scores, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err = conn.SetDeadline(deadline); err != nil {
		return 0, scores, err
	}
	if _, err = conn.Write([]byte{'C', 'H', 'V', '1', mask}); err != nil {
		return 0, scores, err
	}
	if mask != 0 {
		if _, err = conn.Write(frame); err != nil {
			return 0, scores, err
		}
	}
	var header [5]byte
	if _, err = io.ReadFull(conn, header[:]); err != nil {
		return 0, scores, err
	}
	if string(header[:4]) != "CHV1" || header[4] > 7 {
		return 0, scores, model.ErrUnsupported
	}
	if err = binary.Read(conn, binary.LittleEndian, &scores); err != nil {
		return 0, scores, err
	}
	for _, score := range scores {
		// -1 表示没有充分证据，绝不能升级成告警。
		if score != -1 && !(score >= 0 && score <= 1) {
			return 0, scores, model.ErrUnsupported
		}
	}
	return header[4], scores, nil
}

// 视觉模型共用每台设备一条视频管线。移动每秒取两帧，模型每秒最多一次。
func analyzeVision(ctx context.Context, rd io.Reader, id string, cfg model.AlgorithmConfig, mask byte,
	out chan<- model.Event, onStall func(), samples ...func(string)) error {
	threshold := model.NormalizeAlgorithm(cfg).Confidence
	if math.IsNaN(threshold) {
		return model.ErrUnsupported
	}
	motion := slices.Contains(model.AlgorithmModels(cfg), "local-motion")
	var timer *time.Timer
	if onStall != nil {
		timer = time.AfterFunc(analysisFrameTimeout, onStall)
		defer timer.Stop()
	}
	frame := make([]byte, visionFrameBytes)
	var prev [160 * 90]byte
	last := make(map[string]time.Time)
	emit := func(name string, score float64) error {
		for _, report := range samples {
			report(name)
		}
		if score < threshold || time.Since(last[name]) < CooldownWindow() {
			return nil
		}
		now := time.Now()
		select {
		case out <- model.Event{DeviceID: id, Type: model.AlgorithmEvent(name), Timestamp: now,
			Data: map[string]any{"detector": name, "score": score}}:
			last[name] = now
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var nextRetry time.Time
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.ReadFull(rd, frame); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if timer != nil && !timer.Reset(analysisFrameTimeout) {
			return context.DeadlineExceeded
		}
		if motion {
			changed := 0
			for i := range prev {
				x, y := i%160, i/160
				p := 3 * ((4*y+2)*640 + 4*x + 2)
				v := byte((29*int(frame[p]) + 150*int(frame[p+1]) + 77*int(frame[p+2])) >> 8)
				if delta := int(v) - int(prev[i]); delta > 24 || delta < -24 {
					changed++
				}
				prev[i] = v
			}
			if n > 0 {
				if err := emit("local-motion", math.Min(1, float64(changed)/(0.2*float64(len(prev))))); err != nil {
					return err
				}
			}
		}
		if (motion && n%2 != 0) || time.Now().Before(nextRetry) {
			continue
		}
		available, scores, err := visionRequest(ctx, os.Getenv("CAMERA_HUB_VISION_SOCKET"), mask, frame)
		if err != nil || available&mask == 0 {
			if !motion {
				if err != nil {
					return err
				}
				return model.ErrUnsupported
			}
			nextRetry = time.Now().Add(10 * time.Second)
			continue
		}
		for i, name := range visionNames {
			if mask&available&(1<<i) == 0 {
				continue
			}
			if err := emit(name, float64(scores[i])); err != nil {
				return err
			}
		}
	}
}
