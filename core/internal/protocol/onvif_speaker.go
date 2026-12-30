package protocol

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strings"

	"camera-hub/internal/model"
)

// ONVIF Media 1 AudioOutputConfiguration.OutputLevel is device-specific,
// not a percentage. Keep the profile and all ONVIF tokens server-side.
type SpeakerVolume struct {
	Level int32 `json:"level"`
	Min   int32 `json:"min"`
	Max   int32 `json:"max"`
}

type onvifOutputConfig struct {
	Token       string `xml:"token,attr"`
	Name        *string
	UseCount    *int32
	OutputToken string
	SendPrimacy *string
	OutputLevel *int32
	// Do not discard vendor extensions when writing a whole configuration.
	Other []struct{} `xml:",any"`
	Attrs []xml.Attr `xml:",any,attr"`
}

func (c *onvifOutputConfig) writable() bool {
	// Namespace declarations do not change the output. An unrecognised
	// vendor attribute, like an extra child, could be lost on a full SET.
	for _, attr := range c.Attrs {
		if attr.Name.Space != "xmlns" && !(attr.Name.Space == "" && attr.Name.Local == "xmlns") {
			return false
		}
	}
	return len(c.Other) == 0
}

type onvifOutputOptions struct {
	Tokens []string `xml:"OutputTokensAvailable"`
	Min    *int32   `xml:"OutputLevelRange>Min"`
	Max    *int32   `xml:"OutputLevelRange>Max"`
}

var ErrSpeakerRange = errors.New("超出设备喇叭音量范围")

// SpeakerVolume queries only the output explicitly bound to the selected
// profile. Never pick the first speaker on a multi-channel recorder.
func (a *ONVIFAdapter) SpeakerVolume(ctx context.Context, level *int32, canWrite func() bool) (SpeakerVolume, error) {
	var v SpeakerVolume
	if !a.speakerMu.TryLock() {
		return v, model.ErrConflict
	}
	defer a.speakerMu.Unlock()
	services, err := a.resolveServices(ctx)
	if err != nil {
		return v, err
	}
	call := func(op, args string) (*onvifResponse, error) {
		return a.soap(ctx, services.media, mediaNS+"/"+op, "<trt:"+op+">"+args+"</trt:"+op+">")
	}
	profiles, err := a.soap(ctx, services.media, mediaNS+"/GetProfiles", "<trt:GetProfiles/>")
	if err != nil {
		return v, err
	}
	sel := selectONVIFProfiles(profiles.Profiles, a.profile, a.device.Capabilities.PTZ, a.device.ONVIFLowPreview && a.profile != "@low")
	var token, output string
	for _, p := range profiles.Profiles {
		if sel.main != "" && p.Token == sel.main {
			if token != "" || len(p.AudioOutput) != 1 || strings.TrimSpace(p.AudioOutput[0].Token) == "" {
				return v, model.ErrUnsupported
			}
			token, output = p.AudioOutput[0].Token, p.AudioOutput[0].OutputToken
		}
	}
	if strings.TrimSpace(token) == "" {
		return v, model.ErrUnsupported
	}
	arg := "<trt:ConfigurationToken>" + xmlEscape(token) + "</trt:ConfigurationToken>"
	cfg, err := call("GetAudioOutputConfiguration", arg)
	if err != nil {
		return v, err
	}
	if len(cfg.OutputConfig) != 1 {
		return v, model.ErrUnsupported
	}
	c := cfg.OutputConfig[0]
	if c.Token != token || c.Name == nil || c.UseCount == nil || c.OutputLevel == nil ||
		strings.TrimSpace(c.OutputToken) == "" || (output != "" && c.OutputToken != output) {
		return v, model.ErrUnsupported
	}
	options, err := call("GetAudioOutputConfigurationOptions", arg+"<trt:ProfileToken>"+xmlEscape(sel.main)+"</trt:ProfileToken>")
	if err != nil {
		return v, err
	}
	if len(options.OutputOptions) != 1 {
		return v, model.ErrUnsupported
	}
	o := options.OutputOptions[0]
	if !slices.Contains(o.Tokens, c.OutputToken) || o.Min == nil || o.Max == nil || *o.Min >= *o.Max || *c.OutputLevel < *o.Min || *c.OutputLevel > *o.Max {
		return v, model.ErrUnsupported
	}
	v = SpeakerVolume{Level: *c.OutputLevel, Min: *o.Min, Max: *o.Max}
	if level == nil || *level == v.Level {
		return v, nil
	}
	if *level < v.Min || *level > v.Max {
		return v, ErrSpeakerRange
	}
	if !c.writable() {
		return v, model.ErrUnsupported
	}
	if canWrite == nil || !canWrite() {
		return v, model.ErrDisabled
	}
	primacy := ""
	if c.SendPrimacy != nil {
		primacy = "<tt:SendPrimacy>" + xmlEscape(*c.SendPrimacy) + "</tt:SendPrimacy>"
	}
	body := fmt.Sprintf(`<trt:Configuration token="%s"><tt:Name>%s</tt:Name><tt:UseCount>%d</tt:UseCount><tt:OutputToken>%s</tt:OutputToken>%s<tt:OutputLevel>%d</tt:OutputLevel></trt:Configuration><trt:ForcePersistence>true</trt:ForcePersistence>`,
		xmlEscape(token), xmlEscape(*c.Name), *c.UseCount, xmlEscape(c.OutputToken), primacy, *level)
	if _, err = call("SetAudioOutputConfiguration", body); err != nil {
		return v, err
	}
	confirmed, err := call("GetAudioOutputConfiguration", arg)
	if err != nil {
		return v, err
	}
	if len(confirmed.OutputConfig) != 1 {
		return v, errors.New("设备未确认喇叭音量")
	}
	readback := confirmed.OutputConfig[0]
	if readback.Token != token || readback.OutputToken != c.OutputToken || readback.OutputLevel == nil || *readback.OutputLevel != *level ||
		readback.Name == nil || *readback.Name != *c.Name ||
		(readback.SendPrimacy == nil) != (c.SendPrimacy == nil) || (c.SendPrimacy != nil && *readback.SendPrimacy != *c.SendPrimacy) {
		return v, errors.New("设备未确认喇叭音量")
	}
	v.Level = *readback.OutputLevel
	return v, nil
}
