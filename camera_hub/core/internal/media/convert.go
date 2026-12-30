package media

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

var ErrBudget = errors.New("兼容转码额度已用完，请尝试子码流或原始编码")

// 只有平台内存中创建的环回输入能进入 FFmpeg 命令行。录像回放使用已经打开的文件描述符。
func conversionInput(src string, file *os.File, opts PreviewOptions, video, audio, encodeVideo bool, sourceFormat format.Format) (*Input, error) {
	if !video && !audio {
		return nil, ErrFormat
	}
	if file == nil {
		u, err := url.Parse(src)
		if err != nil || u.Scheme != "rtsp" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !net.ParseIP(u.Hostname()).IsLoopback() {
			return nil, ErrSource
		}
	}
	cmdPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, ErrFormat
	}
	var releases []func()
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			for _, fn := range releases {
				fn()
			}
		})
	}
	if video && encodeVideo {
		if opts.Limiter == nil || !opts.Limiter.TryAcquire() {
			return nil, ErrBudget
		}
		releases = append(releases, opts.Limiter.Release)
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "1", "-filter_threads", "1"}
	vaapi := video && encodeVideo && os.Getenv("CAMERA_HUB_PREVIEW_VAAPI") == "1"
	if vaapi {
		args = append(args, "-vaapi_device", "/dev/dri/renderD128")
	}
	if file != nil {
		if opts.ReplayOffset > 0 {
			// Seek on the already opened descriptor. Preserve the preceding GOP
			// and its audio together when packet-copying video.
			args = append(args, "-ss", strconv.FormatFloat(opts.ReplayOffset.Seconds(), 'f', 3, 64))
			if !encodeVideo {
				args = append(args, "-noaccurate_seek")
			}
		}
		args = append(args, "-re", "-protocol_whitelist", "fd", "-i", "fd:")
	} else {
		tracks := "video+audio"
		if !video {
			tracks = "audio"
		} else if !audio {
			tracks = "video"
		}
		args = append(args, "-rtsp_transport", "tcp", "-timeout", "12000000", "-allowed_media_types", tracks,
			"-analyzeduration", "750000", "-probesize", "524288", "-i", src)
	}
	in := &Input{Close: cleanup, converted: file == nil}
	var sockets []*net.UDPConn
	add := func(m *description.Media) error {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return ErrSource
		}
		sockets = append(sockets, conn)
		releases = append(releases, func() { _ = conn.Close() })
		in.Medias = append(in.Medias, m)
		dest := url.URL{Scheme: "rtp", Host: conn.LocalAddr().String(), RawQuery: "pkt_size=1170"}
		args = append(args, "-f", "rtp", "-rtpflags", "skip_rtcp", "-payload_type", strconv.Itoa(int(m.Formats[0].PayloadType())), dest.String())
		return nil
	}
	if video {
		args = append(args, "-map", "0:v:0", "-an")
		var f format.Format = &format.H264{PayloadTyp: 96, PacketizationMode: 1}
		if encodeVideo {
			if vaapi {
				args = append(args, "-vf", "format=nv12,hwupload", "-c:v", "h264_vaapi")
			} else {
				args = append(args, "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-tune", "zerolatency", "-pix_fmt", "yuv420p", "-profile:v", "baseline")
			}
			args = append(args, "-g", "25", "-bf", "0")
			if len(opts.Bitrate) == 1 && opts.Bitrate >= "1" && opts.Bitrate <= "8" {
				args = append(args, "-b:v", opts.Bitrate+"M")
			}
		} else {
			args = append(args, "-c:v", "copy")
			switch sourceFormat.(type) {
			case *format.H265:
				f = &format.H265{PayloadTyp: 96}
				args = append(args, "-bsf:v", "hevc_mp4toannexb")
			case *format.H264:
				args = append(args, "-bsf:v", "h264_mp4toannexb")
			default:
				cleanup()
				return nil, ErrFormat
			}
		}
		if err := add(&description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{f}}); err != nil {
			cleanup()
			return nil, err
		}
	}
	if audio {
		args = append(args, "-map", "0:a:0", "-vn", "-ac", "1", "-ar", "48000", "-c:a", "libopus", "-application", "lowdelay", "-b:a", "32k")
		if err := add(&description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{&format.Opus{PayloadTyp: 111, ChannelCount: 1}}}); err != nil {
			cleanup()
			return nil, err
		}
	}
	in.Run = func(ctx context.Context, send Sink) error {
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		cmd := exec.CommandContext(run, cmdPath, args...)
		cmd.Stdin = file
		cmd.Env = make([]string, 0, 5)
		for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
			if value, ok := os.LookupEnv(key); ok {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
		if err := cmd.Start(); err != nil {
			return ErrSource
		}
		var group sync.WaitGroup
		for i, c := range sockets {
			group.Add(1)
			go func() {
				defer group.Done()
				var raw [2048]byte
				for {
					_ = c.SetReadDeadline(time.Now().Add(18 * time.Second))
					n, addr, err := c.ReadFromUDP(raw[:])
					if err != nil {
						cancel()
						return
					}
					if !addr.IP.IsLoopback() {
						continue
					}
					var p rtp.Packet
					if p.Unmarshal(raw[:n]) != nil || p.Version != 2 || p.PayloadType != in.Medias[i].Formats[0].PayloadType() {
						continue
					}
					send(in.Medias[i], p.Clone())
				}
			}()
		}
		err := cmd.Wait()
		for _, c := range sockets {
			_ = c.Close()
		}
		group.Wait()
		if err != nil {
			return ErrSource
		}
		return nil
	}
	return in, nil
}

func (s *Stream) convert(ctx context.Context, opts PreviewOptions, video, audio bool) (*Stream, error) {
	key := "audio"
	if video {
		key = "video"
		if audio {
			key = "both"
		}
	}
	return s.variants.Open(ctx, key, func(context.Context) (*Input, error) {
		return conversionInput(s.LocalURL(), nil, opts, video, audio, video, nil)
	})
}

func recordingInput(file *os.File, opts PreviewOptions) (*Input, error) {
	var init fmp4.Init
	if err := init.Unmarshal(file); err != nil {
		return nil, ErrFormat
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, ErrSource
	}
	var video format.Format
	var audio bool
	for _, track := range init.Tracks {
		switch track.Codec.(type) {
		case *codecs.H264:
			video = &format.H264{PayloadTyp: 96, PacketizationMode: 1}
		case *codecs.H265:
			video = &format.H265{PayloadTyp: 96}
		default:
			if !track.Codec.IsVideo() {
				audio = true
			}
		}
	}
	if video == nil {
		return nil, ErrFormat
	}
	_, hevc := video.(*format.H265)
	return conversionInput("", file, opts, true, audio, hevc && opts.Transcode, video)
}

// Replay owns file after entry. Start playback when ICE connects, not while the client is gathering candidates.
func Replay(ctx, life context.Context, file *os.File, offer []byte, limit Limiter, offset time.Duration) ([]byte, error) {
	raw := strings.ToLower(string(offer))
	input, err := recordingInput(file, PreviewOptions{ReplayOffset: offset, Transcode: !strings.Contains(raw, "h265/"), Limiter: limit})
	if err != nil {
		file.Close()
		return nil, err
	}
	var once sync.Once
	closeAll := func() { once.Do(func() { input.release(); _ = file.Close() }) }
	result, err := answer(ctx, life, offer, func(peerCtx context.Context, pc *webrtc.PeerConnection, connected <-chan struct{}) (func(), error) {
		outputs := make(map[*description.Media]*webrtc.TrackLocalStaticRTP)
		for _, m := range input.Medias {
			if !strings.Contains(raw, "m="+string(m.Type)+" ") {
				continue
			}
			track, err := newTrack(pc, codec(m.Formats[0]), string(m.Type))
			if err != nil {
				return nil, err
			}
			outputs[m] = track
		}
		if len(outputs) == 0 {
			return nil, ErrFormat
		}
		run, cancel := context.WithCancel(peerCtx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer closeAll()
			select {
			case <-run.Done():
				return
			case <-connected:
			}
			_ = input.Run(run, func(m *description.Media, p *rtp.Packet) {
				if tr := outputs[m]; tr != nil {
					_ = tr.WriteRTP(p)
				}
			})
			go pc.Close()
		}()
		return func() { cancel(); <-done }, nil
	})
	if err != nil {
		closeAll()
	}
	return result, err
}
