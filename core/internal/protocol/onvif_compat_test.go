package protocol

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
)

// 直接调用 SOAP 处理函数，避免监听端口，允许用虚拟时间验证长轮询。
type onvifMemoryTransport func(http.ResponseWriter, *http.Request, string)

func (serve onvifMemoryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body == nil {
		r.Body = http.NoBody
	}
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	w := httptest.NewRecorder()
	serve(w, r, string(body))
	return w.Result(), nil
}

func TestONVIFShortLeaseRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var creates, pulls int
		var renewals, releases atomic.Int32
		service := url.URL{Scheme: "http", Host: net.JoinHostPort(t.Name(), "8080"), Path: "/events/subscribe"}
		transport := onvifMemoryTransport(func(w http.ResponseWriter, r *http.Request, body string) {
			if strings.Contains(body, pullMessages) || strings.Contains(body, subscriptionManager) {
				if r.URL.Host != service.Host || r.URL.Path != "/events/manager" {
					t.Error("relative subscription reference lost the event service port or path")
				}
			}
			switch {
			case strings.Contains(body, "GetCapabilities"):
				respondONVIF(w, "<GetCapabilitiesResponse><Capabilities><Events><XAddr>"+xmlEscape(service.String())+"</XAddr></Events></Capabilities></GetCapabilitiesResponse>")
			case strings.Contains(body, getEventProperties):
				respondONVIF(w, "<GetEventPropertiesResponse/>")
			case strings.Contains(body, createPullPoint):
				creates++
				respondONVIF(w, `<CreatePullPointSubscriptionResponse><SubscriptionReference><Address>manager</Address></SubscriptionReference><TerminationTime>PT60S</TerminationTime></CreatePullPointSubscriptionResponse>`)
			case strings.Contains(body, pullMessages):
				pulls++
				if creates > 1 {
					respondONVIF(w, `<PullMessagesResponse><NotificationMessage><Topic>VideoSource/MotionAlarm</Topic><Message><Message><Data><SimpleItem Name="State" Value="true"/></Data></Message></Message></NotificationMessage></PullMessagesResponse>`)
					return
				}
				if pulls == 1 {
					// 固件首次拉取后才报告实际租期。
					respondONVIF(w, `<PullMessagesResponse><TerminationTime>PT2S</TerminationTime><NotificationMessage><Topic>VideoSource/MotionAlarm</Topic><Message><Message><Data><SimpleItem Name="IsHuman" Value="true"/></Data></Message></Message></NotificationMessage></PullMessagesResponse>`)
					return
				}
				var req struct {
					Timeout string `xml:"Body>PullMessages>Timeout"`
				}
				if xml.Unmarshal([]byte(body), &req) != nil {
					t.Error("invalid pull request")
				}
				wait, err := time.ParseDuration(strings.ToLower(strings.TrimPrefix(req.Timeout, "PT")))
				if err != nil || wait <= 0 {
					t.Error("missing or invalid long poll timeout")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(wait):
				}
				respondONVIF(w, "<PullMessagesResponse/>")
			case strings.Contains(body, subscriptionManager+"RenewRequest"):
				if renewals.Add(1) == 1 {
					respondONVIF(w, "<RenewResponse><TerminationTime>PT2S</TerminationTime></RenewResponse>")
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			case strings.Contains(body, subscriptionManager+"UnsubscribeRequest"):
				releases.Add(1)
				respondONVIF(w, "<UnsubscribeResponse/>")
			default:
				t.Error("unexpected subscription request")
				w.WriteHeader(http.StatusBadRequest)
			}
		})
		a := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: t.Name()}, &http.Client{Transport: transport}, nil)
		ctx, cancel := context.WithCancel(t.Context())
		events, err := a.Events(ctx)
		if err != nil {
			cancel()
			t.Fatal("could not start subscription")
		}
		defer func() {
			cancel()
			for range events {
			}
		}()
		synctest.Wait()
		if a.EventStatus() != "subscribed" || a.EventEpoch() != 0 {
			t.Fatal("first successful pull did not activate subscription")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if renewals.Load() != 1 || releases.Load() != 0 || a.EventStatus() != "subscribed" || a.EventEpoch() != 0 {
			t.Fatal("short lease was not renewed in place")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if renewals.Load() != 2 || releases.Load() != 1 || a.EventStatus() != "retrying" || a.EventEpoch() != 1 {
			t.Fatalf("short lease missed renewal or failed to enter retry (renewals=%d releases=%d)", renewals.Load(), releases.Load())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		// 故意保留第一轮的未读事件，确认消费时不会被算作重连后的新证据。
		select {
		case event, ok := <-events:
			if !ok || event.Type != model.EventHuman || event.Data["subscription_epoch"] != uint64(0) {
				t.Fatal("buffered notification lost its original subscription epoch")
			}
		default:
			t.Fatal("missing buffered notification")
		}
		select {
		case event, ok := <-events:
			if !ok || event.Type != model.EventMotion || event.Data["subscription_epoch"] != uint64(1) || a.EventStatus() != "subscribed" || a.EventEpoch() != 1 {
				t.Fatal("replacement subscription did not reactivate")
			}
		default:
			t.Fatal("missing event after renewal failure")
		}
		cancel()
		for range events {
		}
		if creates != 2 || releases.Load() != 2 || a.EventStatus() != "idle" {
			t.Fatal("subscription cleanup incomplete")
		}
	})
}

// 由 gortsplib 编解码协商报文。收到 PLAY 后断开，避免媒体池启动本地监听。
func observeReplayPlay(peer net.Conn, path, mode string) bool {
	c := conn.NewConn(bufio.NewReader(peer), peer)
	for _, method := range []base.Method{base.Options, base.Describe, base.Setup, base.Play} {
		req, err := c.ReadRequest()
		if err != nil || req.Method != method {
			return false
		}
		res := base.Response{StatusCode: base.StatusOK, Header: base.Header{"CSeq": req.Header["CSeq"]}}
		timed := strings.HasPrefix(mode, "timed")
		if method == base.Setup || method == base.Play {
			if (strings.Join(req.Header["Require"], "") == "onvif-replay") != timed {
				return false
			}
		}
		switch method {
		case base.Describe:
			if req.URL.Path != path {
				return false
			}
			desc := description.Session{Medias: []*description.Media{{
				Type:    description.MediaTypeVideo,
				Formats: []format.Format{&format.H264{PayloadTyp: 96, PacketizationMode: 1}},
			}}}
			res.Header["Content-Type"] = base.HeaderValue{"application/sdp"}
			res.Body, err = desc.Marshal()
			if err != nil {
				return false
			}
		case base.Setup:
			if mode == "timedUnsupported" {
				res.StatusCode = base.StatusOptionNotSupported
				return c.WriteResponse(&res) == nil
			}
			res.Header["Transport"] = req.Header["Transport"]
		case base.Play:
			expected := "npt=0-"
			if timed {
				expected = "clock=20260101T230405Z-"
				if mode == "timedFraction" {
					expected = "clock=20260101T230405.123Z-"
				}
			}
			if strings.Join(req.Header["Range"], "") != expected {
				return false
			}
			if mode == "timedMissing" {
				res.StatusCode = base.StatusInvalidRange
				return c.WriteResponse(&res) == nil
			}
			if mode == "timedRelative" {
				res.Header["Range"] = base.HeaderValue{"npt=0-"}
				return c.WriteResponse(&res) == nil
			}
			return strings.TrimSuffix(req.URL.Path, "/") == path
		}
		if c.WriteResponse(&res) != nil {
			return false
		}
	}
	return false
}

func TestONVIFNativeReplayInput(t *testing.T) {
	for _, tc := range []struct{ name, denied string }{
		{"direct", ""}, {"nested", ""}, {"foreign", ""},
		{"legacy", ""}, {"whitespace", ""}, {"legacyDenied", "GetCapabilities"},
		{"timed", ""}, {"timedFraction", ""}, {"timedUnsupported", ""}, {"timedMissing", ""}, {"timedRelative", ""},
		{"denyServices", "GetServices"}, {"denyList", "GetRecordings"}, {"denyReplay", "GetReplayUri"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := net.IPv6loopback.String()
			input := url.URL{Scheme: "rtsp", Host: net.JoinHostPort(host, "8554"), Path: "/" + t.Name()}
			if tc.name == "foreign" {
				input.Host = net.JoinHostPort(netip.IPv6Loopback().Next().String(), input.Port())
			}
			transport := onvifMemoryTransport(func(w http.ResponseWriter, _ *http.Request, body string) {
				switch {
				case tc.denied != "" && strings.Contains(body, tc.denied):
					w.WriteHeader(http.StatusUnauthorized)
				case strings.Contains(body, "GetServices") && strings.HasPrefix(tc.name, "legacy"):
					w.WriteHeader(http.StatusNotImplemented)
				case strings.Contains(body, "GetCapabilities") && tc.name == "legacy":
					respondONVIF(w, `<GetCapabilitiesResponse><Capabilities><Extension><Recording><XAddr>/rec</XAddr></Recording><Replay><XAddr>/play</XAddr></Replay></Extension></Capabilities></GetCapabilitiesResponse>`)
				case strings.Contains(body, "GetServices") && tc.name == "whitespace":
					respondONVIF(w, `<GetServicesResponse><Service><Namespace> `+recordingNS+` </Namespace><XAddr>recordings</XAddr></Service><Service><Namespace> `+replayNS+` </Namespace><XAddr>replay</XAddr></Service></GetServicesResponse>`)
				case strings.Contains(body, "GetServices"):
					respondONVIF(w, `<GetServicesResponse><Service><Namespace>`+recordingNS+`</Namespace><XAddr>recordings</XAddr></Service><Service><Namespace>`+replayNS+`</Namespace><XAddr>replay</XAddr></Service></GetServicesResponse>`)
				case strings.Contains(body, "GetRecordings"):
					respondONVIF(w, `<GetRecordingsResponse><RecordingItem><RecordingToken>1</RecordingToken></RecordingItem></GetRecordingsResponse>`)
				case strings.Contains(body, "GetReplayUri"):
					setup := strings.Index(body, "<trp:StreamSetup>")
					recording := strings.Index(body, "<trp:RecordingToken>")
					if setup < 0 || recording < setup {
						t.Error("GetReplayUri must send StreamSetup before RecordingToken")
					}
					payload := "<trp:Uri>" + xmlEscape(input.String()) + "</trp:Uri>"
					if tc.name == "nested" {
						payload = "<MediaUri>" + payload + "</MediaUri>"
					} else if tc.name == "foreign" {
						// 无效的直接 Uri 不允许通过另一层包装回退。
						local := input
						local.Host = net.JoinHostPort(host, input.Port())
						payload += "<MediaUri><Uri>" + xmlEscape(local.String()) + "</Uri></MediaUri>"
					}
					respondONVIF(w, `<trp:GetReplayUriResponse xmlns:trp="`+replayNS+`">`+payload+`</trp:GetReplayUriResponse>`)
				default:
					t.Error("unexpected replay request")
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			cfg := model.DeviceConfig{ID: "archive", Protocol: model.ProtocolONVIF, Enabled: true, ONVIFEndpoint: "[" + host + "]"}
			adapter, err := NewAdapter(cfg, &http.Client{Transport: transport}, nil, model.TranscodeConfig{}, nil)
			if err != nil {
				t.Fatal("could not create native adapter")
			}
			a := adapter.(*ONVIFAdapter)
			defer a.Close()

			played := make(chan bool, 1)
			a.dial = func(_ context.Context, _, target string) (net.Conn, error) {
				if tc.name == "foreign" || tc.denied != "" || target != input.Host {
					t.Error("unexpected replay destination")
					return nil, media.ErrSource
				}
				client, peer := net.Pipe()
				go func() {
					defer peer.Close()
					played <- observeReplayPlay(peer, input.Path, tc.name)
				}()
				return client, nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			var start time.Time
			if strings.HasPrefix(tc.name, "timed") {
				start = time.Date(2026, 1, 2, 7, 4, 5, 0, time.FixedZone("local", 8*3600))
				if tc.name == "timedFraction" {
					start = start.Add(123 * time.Millisecond)
				}
			}
			answer, err := a.AnswerArchiveAt(ctx, 1, nil, start)
			if len(answer) != 0 || err == nil {
				t.Fatal("expected replay negotiation to stop")
			}
			if tc.denied != "" {
				if !errors.Is(err, model.ErrInvalidCredentials) {
					t.Fatal("replay lost the SOAP authentication error")
				}
				return
			}
			if tc.name == "foreign" {
				return
			}
			want := media.ErrSource
			switch tc.name {
			case "timedUnsupported", "timedRelative":
				want = model.ErrUnsupported
			case "timedMissing":
				want = model.ErrNotFound
			}
			select {
			case ok := <-played:
				if !ok || !errors.Is(err, want) {
					t.Fatal("incorrect replay request or disconnect handling")
				}
			case <-ctx.Done():
				t.Fatal("native RTSP client did not request playback")
			}
		})
	}
}

func TestONVIFDeviceAddressForms(t *testing.T) {
	ip := netip.IPv6Loopback()
	cfg := model.DeviceConfig{ONVIFEndpoint: "[" + ip.String() + "]?mode=test"}
	a := NewONVIFAdapter(cfg, nil, nil)
	if a.endpoint == nil || a.endpoint.RawQuery != "mode=test" || a.endpoint.Path == "" {
		t.Error("default device path changed the original query")
	}
	for _, scheme := range []string{"http", "rtsp"} {
		u := url.URL{Scheme: scheme, Host: net.JoinHostPort(ip.StringExpanded(), "8080")}
		got, err := a.deviceURL(u.String(), scheme == "rtsp")
		if err != nil || got.Hostname() != ip.String() || got.Port() != u.Port() {
			t.Errorf("equivalent IPv6 form rejected or port changed for %s", scheme)
		}
		u.Host = net.JoinHostPort(ip.Next().String(), u.Port())
		if _, err := a.deviceURL(u.String(), scheme == "rtsp"); err == nil {
			t.Error("different device accepted")
		}
	}
}
