package protocol

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"camera-hub/internal/model"
)

func TestONVIFSpeakerPreservesOutputBinding(t *testing.T) {
	const binding = `<tt:AudioOutputConfiguration token="cfg"><tt:OutputToken>speaker</tt:OutputToken></tt:AudioOutputConfiguration>`
	const config = `<trt:Configuration token="cfg"><tt:Name>speaker</tt:Name><tt:UseCount>1</tt:UseCount><tt:OutputToken>speaker</tt:OutputToken><tt:SendPrimacy>mode</tt:SendPrimacy><tt:OutputLevel>5</tt:OutputLevel></trt:Configuration>`
	for _, tc := range []struct {
		name, profile, current string
		write, confirmed       bool
	}{
		{"normal", binding, config, true, true},
		{"local namespace", binding, strings.Replace(config, "token=", `xmlns:tt="http://www.onvif.org/ver10/schema" token=`, 1), true, true},
		{"duplicate binding", binding + binding, config, false, false},
		{"wrong physical output", strings.Replace(binding, ">speaker<", ">second<", 1), config, false, false},
		{"vendor attribute", binding, strings.Replace(config, "token=", `ext:mode="keep" token=`, 1), false, false},
		{"duplicate config", binding, config + config, false, false},
		{"changed duplex mode", binding, config, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			var scoped atomic.Bool
			camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				body := string(raw)
				var response string
				switch {
				case strings.Contains(body, "<tds:GetCapabilities>"):
					response = "<GetCapabilitiesResponse/>"
				case strings.Contains(body, "<trt:GetProfiles/>"):
					response = `<trt:GetProfilesResponse><trt:Profiles token="selected"><tt:Extension>` + tc.profile + `</tt:Extension></trt:Profiles></trt:GetProfilesResponse>`
				case strings.Contains(body, "<trt:GetAudioOutputConfiguration>"):
					cfg := tc.current
					if writes.Load() != 0 {
						cfg = strings.ReplaceAll(cfg, ">5<", ">6<")
						if tc.name == "changed duplex mode" {
							cfg = strings.ReplaceAll(cfg, ">mode<", ">other<")
						}
					}
					response = "<trt:GetAudioOutputConfigurationResponse>" + cfg + "</trt:GetAudioOutputConfigurationResponse>"
				case strings.Contains(body, "<trt:GetAudioOutputConfigurationOptions>"):
					scoped.Store(strings.Contains(body, "<trt:ProfileToken>selected</trt:ProfileToken>"))
					response = "<trt:GetAudioOutputConfigurationOptionsResponse><trt:Options><tt:OutputTokensAvailable>speaker</tt:OutputTokensAvailable><tt:OutputLevelRange><tt:Min>1</tt:Min><tt:Max>10</tt:Max></tt:OutputLevelRange></trt:Options></trt:GetAudioOutputConfigurationOptionsResponse>"
				case strings.Contains(body, "<trt:SetAudioOutputConfiguration>"):
					writes.Add(1)
					response = "<trt:SetAudioOutputConfigurationResponse/>"
				default:
					t.Error("unexpected speaker operation")
				}
				_, _ = io.WriteString(w, `<Envelope xmlns:tt="http://www.onvif.org/ver10/schema" xmlns:trt="http://www.onvif.org/ver10/media/wsdl" xmlns:ext="urn:vendor"><Body>`+response+"</Body></Envelope>")
			}))
			defer camera.Close()
			a := NewONVIFAdapter(model.DeviceConfig{ONVIFEndpoint: camera.URL, ONVIFProfile: "selected"}, camera.Client(), nil)
			defer a.Close()
			if tc.name == "vendor attribute" {
				if v, err := a.SpeakerVolume(t.Context(), nil, nil); err != nil || v.Level != 5 || writes.Load() != 0 {
					t.Fatal("read-only level unavailable for extended configuration")
				}
			}
			level := int32(6)
			v, err := a.SpeakerVolume(t.Context(), &level, func() bool { return true })
			if (err == nil) != tc.confirmed || (tc.confirmed && v.Level != level) || (writes.Load() != 0) != tc.write || writes.Load() > 1 {
				t.Fatal("speaker write or readback did not respect binding")
			}
			if tc.write && !scoped.Load() {
				t.Fatal("output range not scoped to the selected media profile")
			}
		})
	}
}
