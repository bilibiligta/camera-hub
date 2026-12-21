package protocol

import (
	"context"
	"errors"
	"strings"

	"camera-hub/internal/model"
)

type onvifSelection struct {
	main, preview, ptz string
}

func singleONVIFProfile(token string) onvifSelection {
	return onvifSelection{main: token, preview: token, ptz: token}
}

func (a *ONVIFAdapter) profiles(ctx context.Context, media string, preview bool) (onvifSelection, error) {
	explicit := a.profile != "" && a.profile != "@low"
	separate := a.device.ONVIFLowPreview && a.profile != "@low"
	// 指定主配置时，录像和控制不能依赖低清预览的发现结果。
	if explicit && (!preview || !separate) {
		return singleONVIFProfile(a.profile), nil
	}
	a.profileMu.Lock()
	defer a.profileMu.Unlock()
	if a.selection.main != "" {
		return a.selection, nil
	}
	result, err := a.soap(ctx, media, mediaNS+"/GetProfiles", `<trt:GetProfiles/>`)
	if err != nil {
		if explicit && errors.Is(err, model.ErrUnsupported) {
			return singleONVIFProfile(a.profile), nil
		}
		return onvifSelection{}, err
	}
	s := selectONVIFProfiles(result.Profiles, a.profile, a.device.Capabilities.PTZ, separate)
	if s.main == "" {
		return s, errors.New("ONVIF 设备没有可用的媒体配置")
	}
	a.selection = s
	return s, nil
}

func (p onvifProfile) score(ptz bool) int {
	score := 0
	if p.Video != nil {
		score += 2
	}
	if ptz && p.PTZ != nil {
		score++
	}
	return score
}

func (p onvifProfile) area() int64 {
	if p.Video == nil || p.Video.Width < 1 || p.Video.Height < 1 || p.Video.Width > 65535 || p.Video.Height > 65535 {
		return 0
	}
	return int64(p.Video.Width) * int64(p.Video.Height)
}

// 先按原有规则选通道，再在同一视频源内选择清晰度，避免多路 NVR 串台。
// 未启用独立预览时沿用设备顺序及 PTZ 优先级。旧的 @low 仍影响整个主通道。
func selectONVIFProfiles(profiles []onvifProfile, configured string, ptz, separate bool) onvifSelection {
	explicit := configured != "" && configured != "@low"
	var base *onvifProfile
	for i := range profiles {
		p := &profiles[i]
		p.Token = strings.TrimSpace(p.Token)
		p.Source = strings.TrimSpace(p.Source)
		if p.Token == "" || (explicit && p.Token != configured) {
			continue
		}
		if base == nil || p.score(ptz) > base.score(ptz) {
			base = p
		}
	}
	if base == nil {
		if explicit {
			return singleONVIFProfile(configured)
		}
		return onvifSelection{}
	}
	s := singleONVIFProfile(base.Token)
	if !separate && configured != "@low" {
		return s
	}
	var low, high *onvifProfile
	for i := range profiles {
		p := &profiles[i]
		area := p.area()
		if p.Token == "" || area == 0 || (configured != "@low" && p.Source != base.Source) {
			continue
		}
		if low == nil || area < low.area() || (area == low.area() && p.score(ptz) > low.score(ptz)) {
			low = p
		}
		if high == nil || area > high.area() || (area == high.area() && p.score(ptz) > high.score(ptz)) {
			high = p
		}
	}
	if low == nil {
		return s
	}
	if configured == "@low" {
		return singleONVIFProfile(low.Token)
	}
	if !explicit {
		s.main = high.Token
		if high.PTZ != nil || base.PTZ == nil {
			s.ptz = high.Token
		}
	}
	if low.area() < high.area() && (!explicit || base.area() > low.area()) {
		s.preview = low.Token
	} else {
		s.preview = s.main
	}
	return s
}

func onvifLowStreamName(id string) string { return ".camera-hub-onvif-low-" + id }

// 每次协商重新登记内存流，确保中继重启后原始对讲通道和低清预览都能恢复。
// 无独立低清配置或摄像头不支持其 URI 时继续预览原通道。
func (a *ONVIFAdapter) StreamURL(ctx context.Context) (string, error) {
	a.previewMu.Lock()
	defer a.previewMu.Unlock()
	if a.closed {
		return "", model.ErrDisabled
	}
	if _, err := a.RawStreamURL(ctx); err != nil {
		return "", err
	}
	low := false
	if a.override == "" && a.device.ONVIFLowPreview {
		services, err := a.resolveServices(ctx)
		if err != nil {
			return "", err
		}
		s, err := a.profiles(ctx, services.media, true)
		if err != nil {
			return "", err
		}
		if s.preview != s.main {
			uri, err := a.sourceForProfile(ctx, services.media, s.preview)
			if err == nil {
				if err = a.go2rtc.EnsureStream(ctx, onvifLowStreamName(a.device.ID), uri); err != nil {
					return "", err
				}
				a.lowRegistered, low = true, true
			} else if !errors.Is(err, model.ErrUnsupported) {
				return "", err
			}
		}
	}
	name, err := a.limiter.preview(ctx, a.go2rtc, a.device.ID, low, a.device.PreviewBitrate)
	if err != nil {
		return "", err
	}
	a.preview = name
	return a.go2rtc.StreamURL(name), nil
}

func (a *ONVIFAdapter) PreviewStreamName() string {
	a.previewMu.Lock()
	defer a.previewMu.Unlock()
	if a.preview == "" {
		return a.device.ID
	}
	return a.preview
}
