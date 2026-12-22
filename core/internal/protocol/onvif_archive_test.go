package protocol

import (
	"camera-hub/internal/model"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
	a := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: server.URL}, server.Client(), nil)
	got, err := a.DeviceArchive(t.Context())
	if err != nil || got.Count != 1 || got.From != "2026-01-01T00:00:00Z" || got.ReplayService || len(got.Windows) != 1 || got.Windows[0].From != got.From || got.Windows[0].Until != "" {
		t.Fatal(got, err)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "private") {
		t.Fatal("device token escaped")
	}
}
