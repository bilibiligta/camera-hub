package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSpeakerVolumeONVIF(t *testing.T) {
	var writes, level atomic.Int32
	var unavailable, missingProfile atomic.Bool
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		msg := string(raw)
		var reply string
		switch {
		case strings.Contains(msg, "<tds:GetCapabilities>"):
			reply = "<GetCapabilitiesResponse/>"
		case strings.Contains(msg, "<trt:GetProfiles/>"):
			reply = `<GetProfilesResponse><Profiles token="other"><Extension><AudioOutputConfiguration token="wrong"/></Extension></Profiles><Profiles token="selected">`
			if !missingProfile.Load() {
				reply += `<Extension><AudioOutputConfiguration token="private&amp;output"/></Extension>`
			}
			reply += "</Profiles></GetProfilesResponse>"
		case strings.Contains(msg, "<trt:GetAudioOutputConfiguration>"):
			if !strings.Contains(msg, "<trt:ConfigurationToken>private&amp;output</trt:ConfigurationToken>") {
				t.Error("wrong output token")
			}
			reply = fmt.Sprintf(`<GetAudioOutputConfigurationResponse><Configuration token="private&amp;output"><Name>private&lt;name</Name><UseCount>2</UseCount><OutputToken>privateSpeaker</OutputToken><SendPrimacy>privateMode</SendPrimacy><OutputLevel>%d</OutputLevel></Configuration></GetAudioOutputConfigurationResponse>`, level.Load())
		case strings.Contains(msg, "<trt:GetAudioOutputConfigurationOptions>"):
			reply = `<GetAudioOutputConfigurationOptionsResponse><Options><OutputTokensAvailable>privateSpeaker</OutputTokensAvailable><OutputLevelRange><Min>-12</Min><Max>6</Max></OutputLevelRange></Options></GetAudioOutputConfigurationOptionsResponse>`
			if unavailable.Load() {
				reply = "<GetAudioOutputConfigurationOptionsResponse/>"
			}
		case strings.Contains(msg, "<trt:SetAudioOutputConfiguration>"):
			writes.Add(1)
			if !strings.Contains(msg, `<trt:Configuration token="private&amp;output"><tt:Name>private&lt;name</tt:Name><tt:UseCount>2</tt:UseCount><tt:OutputToken>privateSpeaker</tt:OutputToken><tt:SendPrimacy>privateMode</tt:SendPrimacy>`) {
				t.Error("non-volume configuration changed")
			}
			if strings.Contains(msg, "<tt:OutputLevel>-8</tt:OutputLevel>") {
				level.Store(-8)
			}
			reply = "<SetAudioOutputConfigurationResponse/>"
		default:
			t.Error("unexpected ONVIF operation")
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "<Envelope><Body>"+reply+"</Body></Envelope>")
	}))
	defer camera.Close()
	s, auth, _ := newTestServer(t)
	defer s.hub.Close()
	admin := adminHeader(t, auth)
	create := `{"id":"sample","protocol":"onvif","enabled":true,"capabilities":{"talk":true},"onvif_profile":"selected","onvif_endpoint":"` + camera.URL + `"}`
	if rec := doRequest(t, s, "POST", "/api/v1/devices", admin, create); rec.Code != 201 {
		t.Fatalf("create failed %d", rec.Code)
	}
	const path = "/api/v1/broadcast/speaker/sample"
	check := func(method, header, body string, code int) string {
		t.Helper()
		rec := doRequest(t, s, method, path, header, body)
		if rec.Code != code || strings.Contains(rec.Body.String(), "private") || strings.Contains(rec.Body.String(), camera.URL) {
			t.Fatalf("unexpected or unsafe speaker response: %d, want %d", rec.Code, code)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	check("GET", "", "", 401)
	check("PUT", "", `{"level":1}`, 401)
	check("POST", admin, "", 405)
	if check("GET", admin, "", 200) != `{"level":0,"min":-12,"max":6}` {
		t.Fatal("device range missing")
	}
	for _, body := range []string{`{}`, `{"level":-13}`, `{"level":7}`, `{"level":1.5}`, `{"level":1,"token":"wrong"}`, `{"level":1}{}`} {
		check("PUT", admin, body, 400)
	}
	unavailable.Store(true)
	check("PUT", admin, `{"level":1}`, 400)
	unavailable.Store(false)
	missingProfile.Store(true)
	check("PUT", admin, `{"level":1}`, 400)
	missingProfile.Store(false)
	check("PUT", admin, `{"level":0}`, 200)
	if writes.Load() != 0 {
		t.Fatal("unexpected speaker write")
	}
	if check("PUT", admin, `{"level":-8}`, 200) != `{"level":-8,"min":-12,"max":6}` {
		t.Fatal("missing readback")
	}
	check("PUT", admin, `{"level":4}`, 502)
	s.hub.SafetyStop()
	check("PUT", admin, `{"level":-5}`, 403)
	if writes.Load() != 2 {
		t.Fatal("speaker write count mismatch")
	}
}
