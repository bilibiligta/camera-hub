package media

import (
	"context"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
)

var previewPath = regexp.MustCompile(`^/[A-Za-z0-9_-][A-Za-z0-9_.-]{0,95}$`)

// HTTP 预览只接受内部媒体池或本机中继生成的单段路径。
func previewSource(src string) (*url.URL, error) {
	u, err := url.Parse(src)
	if err != nil || u.Scheme != "rtsp" || u.User != nil || !previewPath.MatchString(u.Path) {
		return nil, ErrSource
	}
	ip := net.ParseIP(u.Hostname())
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 || (!ip.IsLoopback() && u.Hostname() != "localhost") {
		return nil, ErrSource
	}
	// 比较规范化结果，排除查询参数、片段、转义路径以及非标准地址。
	safe := url.URL{Scheme: "rtsp", Host: net.JoinHostPort(u.Hostname(), strconv.Itoa(int(port))), Path: u.Path}
	if src != safe.String() {
		return nil, ErrSource
	}
	if u.Hostname() == "localhost" {
		safe.Host = net.JoinHostPort("127.0.0.1", u.Port())
	}
	return &safe, nil
}

// HTTPPreviewNeedsTranscode 只查询本机已共享视频轨，不建立额外的设备媒体会话。
func HTTPPreviewNeedsTranscode(ctx context.Context, src string) (bool, error) {
	u, err := previewSource(src)
	if err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	var dialer net.Dialer
	client, endpoint, err := RTSPClient(u.String(), func(dialCtx context.Context, network, address string) (net.Conn, error) {
		if address != u.Host {
			return nil, ErrSource
		}
		return dialer.DialContext(dialCtx, network, address)
	}, false)
	if err != nil {
		return false, ErrSource
	}
	stop := context.AfterFunc(ctx, client.Close)
	defer func() {
		if stop() {
			client.Close()
		}
	}()
	desc, _, err := client.Describe(endpoint)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		return false, ErrSource
	}
	for _, track := range desc.Medias {
		if track.IsBackChannel || track.Type != description.MediaTypeVideo || len(track.Formats) == 0 {
			continue
		}
		_, h264 := track.Formats[0].(*format.H264)
		return !h264, nil
	}
	return false, ErrFormat
}

// 从 WebRTC 自动切换时，最后一位观看者退出后旧编码器仍需短暂的清理时间。
// 只等现有额度自然归还，不抢占其他会话，也不允许无限排队。
func acquirePreviewSlot(ctx context.Context, limit Limiter) error {
	if limit == nil {
		return ErrBudget
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if limit.TryAcquire() {
		return nil
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-wait.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return ErrBudget
		case <-tick.C:
			if wait.Err() == nil && limit.TryAcquire() {
				return nil
			}
		}
	}
}

// WriteHTTPPreview 将共享本地 RTSP 输入封装为可连续追加到 MSE 的 fragmented MP4。
// 调用者负责鉴权、HTTP 写入期限和响应头。设备原始返回与 FFmpeg 错误不向外传递。
func WriteHTTPPreview(ctx context.Context, src string, out io.Writer, encodeVideo bool, limit Limiter) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	local, err := previewSource(src)
	if out == nil || err != nil {
		return ErrSource
	}
	src = local.String()
	if encodeVideo {
		if err := acquirePreviewSlot(ctx, limit); err != nil {
			return err
		}
		defer limit.Release()
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "1", "-filter_threads", "1"}
	vaapi := encodeVideo && os.Getenv("CAMERA_HUB_PREVIEW_VAAPI") == "1"
	if vaapi {
		args = append(args, "-vaapi_device", "/dev/dri/renderD128")
	}
	args = append(args, "-rtsp_transport", "tcp", "-timeout", "12000000", "-allowed_media_types", "video+audio",
		"-analyzeduration", "750000", "-probesize", "524288", "-fflags", "+genpts", "-i", src,
		"-map", "0:v:0", "-map", "0:a:0?", "-map_metadata", "-1", "-map_chapters", "-1")
	switch {
	case !encodeVideo:
		args = append(args, "-c:v", "copy")
	case vaapi:
		args = append(args, "-vf", "format=nv12,hwupload", "-c:v", "h264_vaapi", "-g", "25", "-bf", "0")
	default:
		args = append(args, "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-tune", "zerolatency",
			"-pix_fmt", "yuv420p", "-profile:v", "baseline", "-g", "25", "-bf", "0", "-crf", "25")
	}
	args = append(args, "-c:a", "aac", "-ar", "48000", "-ac", "1", "-b:a", "64k",
		"-f", "mp4", "-movflags", "+empty_moov+default_base_moof+frag_keyframe",
		"-frag_duration", "500000", "-flush_packets", "1", "pipe:1")
	run, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(run, "ffmpeg", args...)
	cmd.Env = []string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	reader, err := cmd.StdoutPipe()
	if err != nil {
		return ErrSource
	}
	defer reader.Close()
	if err := cmd.Start(); err != nil {
		return ErrSource
	}
	defer func() {
		stop()
		_ = cmd.Wait()
	}()
	// 音视频源长时间没有输出时不让进程和转码名额一直挂起。
	const idle = 18 * time.Second
	timer := time.AfterFunc(idle, stop)
	defer timer.Stop()
	var buf [32768]byte
	for {
		n, err := reader.Read(buf[:])
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if n > 0 {
			if !timer.Reset(idle) {
				return ErrSource
			}
			written, e := out.Write(buf[:n])
			if e != nil {
				return e
			}
			if written != n {
				return io.ErrShortWrite
			}
			if flusher, ok := out.(interface{ Flush() }); ok {
				flusher.Flush()
			}
		}
		if err != nil {
			return ErrSource
		}
	}
}
