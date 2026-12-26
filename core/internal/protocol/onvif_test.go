package protocol

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/model"
)

func TestSourceURLRequestsUnicastRTSP(t *testing.T) {
	var requestBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read SOAP request: %v", err)
			return
		}
		if !strings.Contains(string(body), "<trt:GetStreamUri>") {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		requestBody = string(body)
		w.Header().Set("Content-Type", "application/soap+xml")
		_, _ = io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:trt="http://www.onvif.org/ver10/media/wsdl"><s:Body><trt:GetStreamUriResponse><trt:MediaUri><tt:Uri xmlns:tt="http://www.onvif.org/ver10/schema">rtsp://127.0.0.1/live</tt:Uri></trt:MediaUri></trt:GetStreamUriResponse></s:Body></s:Envelope>`)
	}))
	defer server.Close()

	adapter := NewONVIFAdapter(model.DeviceConfig{
		ID:            "test-camera",
		Protocol:      model.ProtocolONVIF,
		ONVIFEndpoint: server.URL,
		ONVIFProfile:  "profile-1",
	}, loopbackClient(t), nil)
	uri, err := adapter.SourceURL(context.Background())
	if err != nil {
		t.Fatalf("SourceURL() error = %v", err)
	}
	if uri != "rtsp://127.0.0.1/live" {
		t.Fatalf("SourceURL() = %q", uri)
	}
	if !strings.Contains(requestBody, "<tt:Stream>RTP-Unicast</tt:Stream>") {
		t.Fatalf("GetStreamUri must request unicast stream setup, request was %q", requestBody)
	}
}

func TestParseXAddrsFiltersAndDeduplicates(t *testing.T) {
	response := []byte(`<d:ProbeMatches xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery"><d:ProbeMatch><d:XAddrs>http://camera.example/onvif/device_service https://camera.example/onvif/device_service http://camera.example/onvif/device_service file:///tmp/invalid http://user:pass@camera.example/onvif</d:XAddrs></d:ProbeMatch></d:ProbeMatches>`)
	got := parseXAddrs(response)
	if len(got) != 2 || got[0] != "http://camera.example/onvif/device_service" || got[1] != "https://camera.example/onvif/device_service" {
		t.Fatalf("parseXAddrs() = %#v", got)
	}
}

func TestDiscoveryMessageIDIsUUID(t *testing.T) {
	first, err := discoveryMessageID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := discoveryMessageID()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first, "urn:uuid:") || first == second {
		t.Fatalf("invalid or repeated discovery IDs")
	}
}

func respondONVIF(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/soap+xml")
	_, _ = io.WriteString(w, `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:other="urn:test"><s:Body>`+body+`</s:Body></s:Envelope>`)
}

func TestONVIFServiceDiscoveryAndProfile(t *testing.T) {
	var capabilities, profiles, streams, resolved, moves, stops atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Error("unexpected relay registration")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		if !strings.Contains(body, "<wsse:Security ") || !strings.Contains(body, "<wsse:Username>cam&amp;user</wsse:Username>") ||
			strings.Contains(body, "x@:#/?!") || !strings.Contains(body, "#PasswordDigest") {
			t.Error("expected WSSE Digest")
		}
		switch r.URL.Path {
		case "/device":
			capabilities.Add(1)
			if !strings.Contains(body, "<tds:GetCapabilities>") {
				t.Error("expected capabilities")
			}
			respondONVIF(w, `<GetCapabilitiesResponse><Capabilities><Media><other:XAddr>/media</other:XAddr></Media><PTZ><XAddr>/ptz</XAddr></PTZ></Capabilities></GetCapabilitiesResponse>`)
		case "/media":
			if strings.Contains(body, "<trt:GetProfiles/>") {
				profiles.Add(1)
				respondONVIF(w, `<other:GetProfilesResponse><Profiles token="metadata"/><Profiles token="aux"><VideoEncoderConfiguration/></Profiles><other:Profiles token="main&amp;1"><VideoEncoderConfiguration/><PTZConfiguration/></other:Profiles></other:GetProfilesResponse>`)
				return
			}
			if !strings.Contains(body, "<trt:ProfileToken>main&amp;1</trt:ProfileToken>") {
				t.Error("unexpected media profile")
			}
			streams.Add(1)
			respondONVIF(w, `<GetStreamUriResponse><MediaUri><other:Uri ttl="60">rtsp://0.0.0.0:8554/live?a=1&amp;b=2</other:Uri></MediaUri></GetStreamUriResponse>`)
		case "/ptz":
			if !strings.Contains(body, "<tptz:ProfileToken>main&amp;1</tptz:ProfileToken>") {
				t.Error("unexpected PTZ profile")
			}
			if strings.Contains(body, "<tptz:Stop>") {
				stops.Add(1)
				respondONVIF(w, `<StopResponse/>`)
				return
			}
			if strings.Contains(body, "<tt:Zoom") {
				if strings.Contains(body, "<tt:PanTilt") || !strings.Contains(body, "<tptz:Timeout>PT0.25S") {
					t.Error("invalid zoom command")
				}
			} else if !strings.Contains(body, `<tt:PanTilt x="-1" y="0"/>`) || !strings.Contains(body, "<tptz:Timeout>PT2S") {
				t.Error("invalid pan command")
			}
			moves.Add(1)
			respondONVIF(w, `<ContinuousMoveResponse/>`)
		default:
			t.Error("unexpected request")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	adapter := NewONVIFAdapter(model.DeviceConfig{
		ID: "camera1", ONVIFEndpoint: server.URL + "/device", Username: "cam&user", Password: "x@:#/?!",
		Capabilities: model.Capabilities{PTZ: true},
	}, loopbackClient(t), &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client()})
	defer adapter.Close()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			stream, err := adapter.StreamURL(t.Context())
			if err != nil || stream != "/api/v1/devices/"+adapter.Device().ID+"/webrtc?profile=main" {
				t.Error("expected only the platform preview route")
			}
			raw, err := adapter.SourceURL(t.Context())
			if err != nil {
				t.Error("native source resolution failed")
				return
			}
			u, err := url.Parse(raw)
			if err != nil || u.Host != "127.0.0.1:8554" || u.User.Username() != "cam&user" || u.RawQuery != "a=1&b=2" {
				t.Error("native source changed the selected host, user or query")
				return
			}
			if p, _ := u.User.Password(); p != "x@:#/?!" {
				t.Error("bad userinfo escaping")
			}
			resolved.Add(1)
		})
	}
	for _, cmd := range []model.PTZCommand{
		{Direction: model.PTZLeft, Speed: 3, DurationMS: 100000},
		{Direction: model.PTZIn, DurationMS: 250},
		{Direction: model.PTZStop},
	} {
		wg.Go(func() {
			if err := adapter.PTZ(t.Context(), cmd); err != nil {
				t.Errorf("PTZ: %v", err)
			}
		})
	}
	wg.Wait()
	if adapter.Device().StreamURL != "" {
		t.Error("StreamURL modified shared device state")
	}
	if capabilities.Load() != 1 || profiles.Load() != 1 || streams.Load() != 4 || resolved.Load() != 4 || moves.Load() != 2 || stops.Load() != 1 {
		t.Error("unexpected service call counts")
	}
	if !errors.Is(adapter.Audio(t.Context(), true), model.ErrUnsupported) {
		t.Error("must not change camera audio settings")
	}
}

func TestONVIFGetServicesFallbackAndFault(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/media" {
			w.WriteHeader(http.StatusBadRequest)
			respondONVIF(w, `<s:Fault><s:Code><s:Value>s:Sender</s:Value><s:Subcode><s:Value>other:NotAuthorized</s:Value></s:Subcode></s:Code><s:Reason>secret-value</s:Reason></s:Fault>`)
		} else if strings.Contains(string(b), "<tds:GetServices>") {
			respondONVIF(w, `<GetServicesResponse><Service><Namespace>`+mediaNS+`</Namespace><XAddr>/media</XAddr></Service></GetServicesResponse>`)
		} else {
			respondONVIF(w, `<s:Fault><s:Code><s:Subcode><s:Value>other:ActionNotSupported</s:Value></s:Subcode></s:Code></s:Fault>`)
		}
	}))
	defer server.Close()
	adapter := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: server.URL}, loopbackClient(t), nil)
	if _, err := adapter.SourceURL(t.Context()); !errors.Is(err, model.ErrInvalidCredentials) || strings.Contains(err.Error(), "secret-value") {
		t.Errorf("unexpected fault %v", err)
	}
}

func TestONVIFDoesNotForwardCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			t.Error("SOAP redirected")
			return
		}
		http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	adapter := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: server.URL + "?secret=value", Username: "camera", Password: "test"}, loopbackClient(t), nil)
	if _, err := adapter.SourceURL(t.Context()); err == nil || strings.Contains(err.Error(), "secret") {
		t.Error("redirect must fail without exposing request URL")
	}
	for _, u := range []string{"rtsp://camera.example/stream", "rtsp://127.0.0.1/stream#params", "file:///invalid", "https://127.0.0.1/other"} {
		if _, err := adapter.deviceURL(u, true); err == nil {
			t.Errorf("accepted untrusted stream %s", u)
		}
	}
	for _, u := range []string{"http://elsewhere.invalid/events", "//elsewhere.invalid/s", "http://user@127.0.0.1/events", "file:///local"} {
		if _, err := adapter.deviceURL(u, false); err == nil {
			t.Errorf("accepted untrusted service %s", u)
		}
	}
}

func TestONVIFSubscriptionRenewReconnectCancel(t *testing.T) {
	var subscriptions, releases, renewals, pulls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		if r.URL.Path == "/pull" && (!strings.Contains(body, `wsa:IsReferenceParameter="true"`) || !strings.Contains(body, `>ref&amp;id</SubscriptionId>`)) {
			t.Error("missing reference parameter")
		}
		switch {
		case r.URL.Path == "/device":
			respondONVIF(w, `<GetCapabilitiesResponse><Capabilities><Events><XAddr>/event</XAddr></Events></Capabilities></GetCapabilitiesResponse>`)
		case r.URL.Path == "/event" && strings.Contains(body, getEventProperties):
			respondONVIF(w, `<GetEventPropertiesResponse><TopicSet><RuleEngine><LineDetector><Crossed/></LineDetector><CellMotionDetector><Motion><MessageDescription><Person/></MessageDescription></Motion></CellMotionDetector></RuleEngine></TopicSet></GetEventPropertiesResponse>`)
		case r.URL.Path == "/event" && strings.Contains(body, createPullPoint):
			subscriptions.Add(1)
			respondONVIF(w, `<CreatePullPointSubscriptionResponse><SubscriptionReference><Address>/pull</Address><ReferenceParameters><other:SubscriptionId>ref&amp;id</other:SubscriptionId></ReferenceParameters></SubscriptionReference><CurrentTime>2020-01-01T00:00:00Z</CurrentTime><TerminationTime>2020-01-01T00:00:00.5Z</TerminationTime></CreatePullPointSubscriptionResponse>`)
		case r.URL.Path == "/pull" && strings.Contains(body, pullMessages):
			n := pulls.Add(1)
			if n == 1 {
				respondONVIF(w, `<s:Fault><s:Code><s:Value>other:ResourceUnknown</s:Value></s:Code></s:Fault>`)
				return
			}
			if renewals.Load() == 0 {
				respondONVIF(w, `<PullMessagesResponse/>`)
				return
			}
			respondONVIF(w, `<PullMessagesResponse>
                <other:NotificationMessage><other:Topic>other:VideoSource/MotionAlarm</other:Topic><Message><Message><Data><SimpleItem Name="State" Value="false"/></Data></Message></Message></other:NotificationMessage>
                <NotificationMessage><Topic>other:RuleEngine/CellMotionDetector/Motion</Topic><Message><Message PropertyOperation="Initialized"><Data><SimpleItem Name="IsMotion" Value="true"/></Data></Message></Message></NotificationMessage>
                <NotificationMessage><Topic>other:RuleEngine/CellMotionDetector/Motion</Topic><Message><Message><Data><SimpleItem Name="IsMotion" Value="0"/></Data></Message></Message></NotificationMessage>
                <NotificationMessage><Topic>other:RuleEngine/LineDetector/Crossed</Topic><Message><other:Message PropertyOperation="Changed" UtcTime="2025-11-20T09:00:00Z"><Data><SimpleItem Name="ObjectId" Value="private"/></Data></other:Message></Message></NotificationMessage>
            </PullMessagesResponse>`)
		case strings.Contains(body, subscriptionManager+"RenewRequest"):
			renewals.Add(1)
			respondONVIF(w, `<RenewResponse><TerminationTime>PT60S</TerminationTime></RenewResponse>`)
		case strings.Contains(body, subscriptionManager+"UnsubscribeRequest"):
			releases.Add(1)
			respondONVIF(w, `<UnsubscribeResponse/>`)
		default:
			t.Error("unexpected subscription request")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	adapter := NewONVIFAdapter(model.DeviceConfig{ID: "cam", ONVIFEndpoint: server.URL + "/device"}, loopbackClient(t), nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events, err := adapter.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	event, open := <-events
	if topics := adapter.EventTopics(); len(topics) != 2 || topics[0] != model.EventLineCross || topics[1] != model.EventMotion {
		t.Fatalf("unexpected topics %v", topics)
	}
	if adapter.EventStatus() != "subscribed" {
		t.Fatal("missing ONVIF subscription state")
	}
	cancel()
	if !open || event.DeviceID != "cam" || event.Type != model.EventLineCross || len(event.Data) != 1 || event.Data["subscription_epoch"] != uint64(1) || event.Timestamp.Format(time.RFC3339) != "2025-11-20T09:00:00Z" {
		t.Error("expected only active line-cross event without sensitive source data")
	}
	select {
	case _, open := <-events:
		if open {
			t.Error("unexpected event after cancellation")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("event channel did not close")
	}
	if adapter.EventStatus() != "idle" {
		t.Fatal("stale ONVIF subscription state")
	}
	if subscriptions.Load() != 2 || releases.Load() != 2 || renewals.Load() != 1 || pulls.Load() != 3 {
		t.Errorf("unexpected subscription lifecycle (%d, %d, %d, %d)", subscriptions.Load(), releases.Load(), renewals.Load(), pulls.Load())
	}
}

func TestONVIFUnsupportedTopicsStillReceivesEvents(t *testing.T) {
	var probes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/device":
			respondONVIF(w, `<GetCapabilitiesResponse><Capabilities><Events><XAddr>/event</XAddr></Events></Capabilities></GetCapabilitiesResponse>`)
		case strings.Contains(string(body), getEventProperties):
			probes.Add(1)
			w.WriteHeader(501)
		case strings.Contains(string(body), createPullPoint):
			respondONVIF(w, `<CreatePullPointSubscriptionResponse><SubscriptionReference><Address>/pull</Address></SubscriptionReference></CreatePullPointSubscriptionResponse>`)
		case strings.Contains(string(body), pullMessages):
			respondONVIF(w, `<PullMessagesResponse><NotificationMessage><Topic>VideoSource/MotionAlarm</Topic><Message><Message><Data><SimpleItem Name="State" Value="true"/></Data></Message></Message></NotificationMessage></PullMessagesResponse>`)
		default:
			respondONVIF(w, `<UnsubscribeResponse/>`)
		}
	}))
	defer server.Close()
	a := NewONVIFAdapter(model.DeviceConfig{ID: "sample", ONVIFEndpoint: server.URL + "/device"}, loopbackClient(t), nil)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	events, err := a.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		if event.Type != model.EventMotion || len(a.EventTopics()) != 0 || probes.Load() != 1 {
			t.Fatal("unexpected fallback")
		}
	case <-ctx.Done():
		t.Fatal("subscription blocked by unsupported topic discovery")
	}
	cancel()
	for range events {
	}
}
