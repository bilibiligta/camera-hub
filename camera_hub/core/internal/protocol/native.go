package protocol

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"
)

type sourceResolver func(context.Context) (string, error)

type NativeProvider interface {
	PreviewURL(string) (string, error)
	MediaInput(context.Context, string) (string, error)
	Warm(context.Context, string) error
}

type GBMediaProvider interface {
	OpenNative(context.Context, string) (*media.Input, error)
}

type nativeMedia struct {
	pool        media.Pool
	id          string
	source, low sourceResolver
	sub         string
	lowPreview  bool
	preview     media.PreviewOptions
	dial        media.Dial
	gb          *GB28181Adapter
	voiceMu     sync.Mutex
	voice       *nativeVoice
	multitrans  bool
	closed      bool
}

// 四类内置适配器共用设备出站策略和转码额度，无需中继地址或注册接口。
type nativeOptions struct {
	client    *http.Client
	transcode model.TranscodeConfig
	limiter   *TranscodeLimiter
}

func (o nativeOptions) dial() media.Dial {
	if o.client == nil {
		return nil
	}
	tr, ok := o.client.Transport.(*http.Transport)
	if !ok || tr == nil || tr == http.DefaultTransport {
		return nil
	}
	return tr.DialContext
}

// 保留显式注入的自定义传输（如内存 SOAP）。禁止隐式使用默认网络传输，
// 也不跟随重定向转发 SOAP 认证报文或国标点流请求头。
func (o nativeOptions) deviceHTTP() *http.Client {
	if o.client == nil || o.client.Transport == nil {
		return nil
	}
	if _, ok := o.client.Transport.(*http.Transport); ok && o.dial() == nil {
		return nil
	}
	client := *o.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

func newNativeMedia(cfg model.DeviceConfig, opts nativeOptions, source sourceResolver) *nativeMedia {
	n := &nativeMedia{id: cfg.ID, source: source, lowPreview: cfg.ONVIFLowPreview, dial: opts.dial()}
	n.multitrans = cfg.TalkProtocol == model.TalkProtocolMultitrans
	user, pass := cfg.Username, cfg.Password
	if cfg.ONVIFVideo == "rtsp" {
		user, pass = "", ""
	}
	n.sub = RTSPWithCredentials(cfg.SubStreamURL, user, pass)
	n.preview.Transcode = cfg.TranscodeH264 && opts.transcode.Enabled
	n.preview.Bitrate = cfg.PreviewBitrate
	if opts.limiter != nil {
		n.preview.Limiter = opts.limiter
	}
	return n
}

func (n *nativeMedia) PreviewURL(profile string) (string, error) {
	if n == nil || (profile != "main" && profile != "sub") || (profile == "sub" && n.sub == "") {
		return "", model.ErrUnsupported
	}
	return "/api/v1/devices/" + url.PathEscape(n.id) + "/webrtc?profile=" + profile, nil
}

func (n *nativeMedia) open(ctx context.Context, profile string, preview bool) (*media.Stream, error) {
	if _, err := n.PreviewURL(profile); err != nil {
		return nil, err
	}
	if n.dial == nil && (n.gb == nil || profile == "sub") {
		return nil, media.ErrSource
	}
	if preview && profile == "main" && n.lowPreview && n.low != nil {
		low, err := n.pool.Open(ctx, "low", func(ctx context.Context) (*media.Input, error) {
			src, err := n.low(ctx)
			if err != nil {
				return nil, err
			}
			return media.PullRTSP(ctx, src, n.dial)
		})
		if !errors.Is(err, model.ErrUnsupported) {
			return low, err
		}
	}
	return n.pool.Open(ctx, profile, func(ctx context.Context) (*media.Input, error) {
		if profile == "sub" {
			return media.PullRTSP(ctx, n.sub, n.dial)
		}
		if n.gb != nil {
			if local, ok := n.gb.local().(GBMediaProvider); ok {
				return local.OpenNative(ctx, n.gb.channel)
			}
		}
		if n.dial == nil || n.source == nil {
			return nil, media.ErrSource
		}
		src, err := n.source(ctx)
		if err != nil {
			return nil, media.ErrSource
		}
		return media.PullRTSP(ctx, src, n.dial)
	})
}

// MediaInput 仅用于本机 FFmpeg。浏览器使用 PreviewURL 和鉴权后的 SDP 信令。
func (n *nativeMedia) MediaInput(ctx context.Context, profile string) (string, error) {
	if profile == "" {
		profile = "main"
	}
	st, err := n.open(ctx, profile, false)
	if err != nil {
		return "", err
	}
	return st.LocalURL(), nil
}

// HTTPPreviewInput preserves the preview-only low profile without changing recordings.
func (n *nativeMedia) HTTPPreviewInput(ctx context.Context, profile string) (string, error) {
	st, err := n.open(ctx, profile, true)
	if err != nil {
		return "", err
	}
	return st.LocalURL(), nil
}

func (n *nativeMedia) AnswerPreview(ctx context.Context, profile string, offer []byte) ([]byte, error) {
	st, err := n.open(ctx, profile, true)
	if err != nil {
		return nil, err
	}
	opts := n.preview
	if profile == "sub" {
		opts.Transcode = false
	}
	return st.Answer(ctx, offer, opts)
}

func (n *nativeMedia) Warm(ctx context.Context, profile string) error {
	st, err := n.open(ctx, profile, true)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-st.Done():
			return media.ErrClosed
		case <-ticker.C:
			if _, err := n.open(ctx, profile, true); err != nil {
				return err
			}
		}
	}
}

func (n *nativeMedia) Close() error {
	if n == nil {
		return nil
	}
	n.voiceMu.Lock()
	n.closed = true
	n.voiceMu.Unlock()
	_ = n.Talk(context.Background(), false)
	n.pool.Close()
	return nil
}

func (n *nativeMedia) MediaStats() (int, int, bool) {
	if n == nil {
		return 0, 0, false
	}
	return n.pool.Stats()
}
