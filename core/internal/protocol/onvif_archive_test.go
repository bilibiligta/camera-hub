package protocol

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"camera-hub/internal/model"
)

func TestDeviceArchive(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(b), "/GetServices<"):
			respondONVIF(w, `<GetServicesResponse><Service><Namespace>`+recordingNS+`</Namespace><XAddr>/rec</XAddr></Service><Service><Namespace>`+searchNS+`</Namespace><XAddr>/find</XAddr></Service><Service><Namespace>`+replayNS+`</Namespace><XAddr>http://other.invalid/play</XAddr></Service></GetServicesResponse>`)
		case strings.Contains(string(b), "/GetRecordingSummary<"):
			respondONVIF(w, `<GetRecordingSummaryResponse><Summary><DataFrom>2026-01-01T08:00:00+08:00</DataFrom><NumberRecordings>1</NumberRecordings></Summary></GetRecordingSummaryResponse>`)
		case r.URL.Path == "/rec":
			respondONVIF(w, `<GetRecordingsResponse><RecordingItem><RecordingToken>private&amp;id</RecordingToken></RecordingItem></GetRecordingsResponse>`)
		case r.URL.Path == "/find" && strings.Contains(string(b), "private&amp;id"):
			respondONVIF(w, `<GetRecordingInformationResponse><RecordingInformation><EarliestRecording>2026-01-01T00:00:00Z</EarliestRecording><LatestRecording>invalid</LatestRecording></RecordingInformation></GetRecordingInformationResponse>`)
		default:
			t.Error("unexpected archive operation")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	a := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: server.URL}, loopbackClient(t), nil)
	got, err := a.DeviceArchive(t.Context())
	if err != nil || got.Count != 1 || got.From != "2026-01-01T00:00:00Z" || got.ReplayService || len(got.Windows) != 1 || got.Windows[0].From != got.From || got.Windows[0].Until != "" {
		t.Fatal(got, err)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "private") {
		t.Fatal("device token escaped")
	}
}

func TestONVIFLegacyArchiveIndex(t *testing.T) {
	transport := onvifMemoryTransport(func(w http.ResponseWriter, r *http.Request, body string) {
		switch {
		case strings.Contains(body, "GetServices"):
			respondONVIF(w, `<s:Fault><s:Code><s:Value>ter:ActionNotSupported</s:Value></s:Code></s:Fault>`)
		case strings.Contains(body, "GetCapabilities"):
			respondONVIF(w, `<GetCapabilitiesResponse><Capabilities><Extension><Recording><XAddr>record</XAddr></Recording><Search><XAddr>search</XAddr></Search><Replay><XAddr>http://other.invalid/replay</XAddr></Replay></Extension></Capabilities></GetCapabilitiesResponse>`)
		case r.URL.Path == "/camera/search" && strings.Contains(body, "GetRecordingSummary"):
			respondONVIF(w, `<GetRecordingSummaryResponse><Summary><DataFrom> 2026-01-01T00:00:00Z </DataFrom><NumberRecordings>1</NumberRecordings></Summary></GetRecordingSummaryResponse>`)
		case r.URL.Path == "/camera/record":
			respondONVIF(w, `<GetRecordingsResponse><RecordingItem><RecordingToken>1</RecordingToken></RecordingItem></GetRecordingsResponse>`)
		case r.URL.Path == "/camera/search" && strings.Contains(body, "GetRecordingInformation"):
			respondONVIF(w, `<GetRecordingInformationResponse><RecordingInformation><LatestRecording> 2026-01-02T00:00:00Z </LatestRecording></RecordingInformation></GetRecordingInformationResponse>`)
		default:
			t.Error("unexpected legacy archive request")
			http.NotFound(w, r)
		}
	})
	a := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: "http://camera.invalid/camera/device"}, &http.Client{Transport: transport}, nil)
	defer a.Close()
	got, err := a.DeviceArchive(t.Context())
	if err != nil || got.ReplayService || got.Count != 1 || got.From != "2026-01-01T00:00:00Z" || len(got.Windows) != 1 || got.Windows[0].Until != "2026-01-02T00:00:00Z" {
		t.Fatal("legacy archive index missing or foreign replay service accepted")
	}
}

func TestReplayArchiveNativeWithoutExposingToken(t *testing.T) {
	feed := nativeTestCamera(t)
	src, _ := url.Parse(feed.LocalURL())
	src.User = url.User(t.Name())
	var registered, requested atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		switch {
		case strings.Contains(body, "GetServices"):
			respondONVIF(w, `<GetServicesResponse><Service><Namespace>`+recordingNS+`</Namespace><XAddr>/rec</XAddr></Service><Service><Namespace>`+replayNS+`</Namespace><XAddr>/replay</XAddr></Service></GetServicesResponse>`)
		case r.URL.Path == "/rec":
			respondONVIF(w, `<GetRecordingsResponse><RecordingItem><RecordingToken>secret&amp;token</RecordingToken></RecordingItem></GetRecordingsResponse>`)
		case r.URL.Path == "/replay":
			if !strings.Contains(body, "secret&amp;token") {
				t.Error("recording token was not escaped")
			}
			requested.Add(1)
			respondONVIF(w, "<GetReplayUriResponse><MediaUri><Uri>"+xmlEscape(src.String())+"</Uri></MediaUri></GetReplayUriResponse>")
		case r.URL.Path == "/api/streams":
			registered.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	a := NewONVIFAdapter(model.DeviceConfig{ID: "cam", ONVIFEndpoint: server.URL}, loopbackClient(t), &Go2RTCClient{BaseURL: server.URL, HTTP: server.Client()})
	defer a.Close()
	native, err := NewAdapter(model.DeviceConfig{ID: "cam", Enabled: true, Protocol: model.ProtocolONVIF, ONVIFEndpoint: server.URL}, loopbackClient(t), nil, model.TranscodeConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer native.(Closer).Close()
	if route, err := native.(ArchiveReplayReader).ReplayArchive(t.Context(), 1); err != nil || route != "/api/v1/devices/cam/archive-play?index=1" || registered.Load() != 0 || requested.Load() != 0 {
		t.Fatal("archive still requires a separate relay or exposes device credentials")
	}
	for _, index := range []int{0, 9} {
		if route, err := a.ReplayArchive(t.Context(), index); err == nil || route != "" {
			t.Fatal("invalid archive index")
		}
	}
	got, err := a.ReplayArchive(t.Context(), 1)
	if err != nil || got != "/api/v1/devices/cam/archive-play?index=1" || requested.Load() != 0 {
		t.Fatal("direct constructor exposed the archive source or resolved it prematurely")
	}
	answer, err := a.AnswerArchive(t.Context(), 1, nativeVideoOffer(t))
	if err != nil || len(answer) == 0 || registered.Load() != 0 || requested.Load() != 1 || feed.Readers() != 1 {
		t.Fatal("expected one native archive connection without relay registration")
	}
	for _, private := range []string{src.Path, src.Host, src.User.String(), "secret"} {
		if strings.Contains(string(answer), private) || strings.Contains(got, private) {
			t.Fatal("private archive data exposed in signaling")
		}
	}
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i, at := range []time.Time{start, start.Add(time.Minute), start} {
		answer, err = a.AnswerArchiveAt(t.Context(), 1, nativeVideoOffer(t), at)
		if err != nil || len(answer) == 0 || registered.Load() != 0 || requested.Load() != int32(i+2) || feed.Readers() != i+2 {
			t.Fatal("timed archive did not establish independent native playback")
		}
	}
	if _, err = a.AnswerArchiveAt(t.Context(), 1, []byte("invalid"), start); err == nil {
		t.Fatal("invalid replay signal was accepted")
	}
	until := time.Now().Add(time.Second)
	for feed.Readers() > 4 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if requested.Load() != 5 || feed.Readers() != 4 {
		t.Fatal("failed seek retained an upstream or interrupted another viewer")
	}
}
