package protocol

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"camera-hub/internal/model"
)

// 部分国行机型从 RTSP 取流，但只接受 MULTITRANS 对讲。仅用户选中时，
// 在本地中继临时注册独立音频源。视频、录像和普通 RTSP 会话均不切换。
func (t *RelayTalk) registerMultitrans(ctx, life context.Context) (string, error) {
	raw, err := t.multitransSource(ctx)
	if err != nil {
		return "", err
	}
	source, err := multitransURL(ctx, raw)
	if err != nil {
		return "", err
	}
	return t.registerVoiceSource(ctx, life, source)
}

func (t *RelayTalk) registerVoiceSource(ctx, life context.Context, source string) (string, error) {
	relay, client := *t.client, *t.client.HTTP
	relay.MemoryOnly = true
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	relay.HTTP = &client
	name := ".camera-hub-talk-" + rand.Text()
	release := func() {
		stop, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		_ = relay.DeleteStream(stop, name)
	}
	if err := relay.EnsureStream(ctx, name, source); err != nil {
		release()
		return "", err
	}
	// 唯一别名避免上一次松手后的异步释放误删下一次对讲。
	context.AfterFunc(life, release)
	return name, nil
}

func multitransURL(ctx context.Context, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "rtsp" || u.Hostname() == "" || u.User == nil || u.User.Username() == "" {
		return "", model.ErrUnsupported
	}
	if pass, ok := u.User.Password(); !ok || pass == "" {
		return "", model.ErrInvalidCredentials
	}
	port := u.Port()
	if port == "" {
		port = "554"
	}
	if v, err := strconv.ParseUint(port, 10, 16); err != nil || v == 0 {
		return "", model.ErrUnsupported
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
	if err != nil {
		return "", model.ErrUnsupported
	}
	for _, addr := range addrs {
		if addr.IP.IsPrivate() {
			return (&url.URL{Scheme: "multitrans", Host: net.JoinHostPort(addr.IP.String(), port), User: u.User}).String(), nil
		}
	}
	return "", model.ErrUnsupported
}
