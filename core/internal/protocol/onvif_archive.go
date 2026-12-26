package protocol

import (
	"camera-hub/internal/media"
	"camera-hub/internal/model"
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	searchNS    = "http://www.onvif.org/ver10/search/wsdl"
	recordingNS = "http://www.onvif.org/ver10/recording/wsdl"
	replayNS    = "http://www.onvif.org/ver10/replay/wsdl"
)

type ArchiveReader interface {
	DeviceArchive(context.Context) (ArchiveIndex, error)
}

type ArchiveReplayReader interface {
	ReplayArchive(context.Context, int) (string, error)
}

type ArchiveWindow struct {
	Index int    `json:"index"`
	From  string `json:"from,omitempty"`
	Until string `json:"until,omitempty"`
}
type ArchiveIndex struct {
	Count         int             `json:"count"`
	From          string          `json:"from,omitempty"`
	Until         string          `json:"until,omitempty"`
	Windows       []ArchiveWindow `json:"windows"`
	ReplayService bool            `json:"replay_service"`
}

func archiveTime(raw string) string {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	if err != nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (a *ONVIFAdapter) archiveServices(ctx context.Context) (map[string]string, error) {
	if a.endpoint == nil || a.http == nil {
		return nil, model.ErrUnsupported
	}
	r, err := a.soap(ctx, a.endpoint.String(), deviceNS+"/GetServices", `<tds:GetServices><tds:IncludeCapability>false</tds:IncludeCapability></tds:GetServices>`)
	endpoints := map[string]string{}
	add := func(namespace, address string) {
		if u, e := a.deviceURL(address, false); e == nil {
			endpoints[namespace] = u.String()
		}
	}
	// 较早固件仅通过 Capabilities.Extension 公布录像服务。认证失败和超时不重试。
	if errors.Is(err, model.ErrUnsupported) {
		caps, e := a.soap(ctx, a.endpoint.String(), deviceNS+"/GetCapabilities",
			`<tds:GetCapabilities><tds:Category>All</tds:Category></tds:GetCapabilities>`)
		if e != nil {
			return nil, e
		}
		add(searchNS, caps.Search)
		add(recordingNS, caps.Recording)
		add(replayNS, caps.Replay)
		return endpoints, nil
	}
	if err != nil {
		return nil, err
	}
	for _, svc := range r.Services {
		switch namespace := strings.TrimSpace(svc.Namespace); namespace {
		case searchNS, recordingNS, replayNS:
			add(namespace, svc.XAddr)
		}
	}
	return endpoints, nil
}

func (a *ONVIFAdapter) DeviceArchive(ctx context.Context) (ArchiveIndex, error) {
	var out ArchiveIndex
	endpoints, err := a.archiveServices(ctx)
	if err != nil {
		return out, err
	}
	out.ReplayService = endpoints[replayNS] != ""
	search := endpoints[searchNS]
	haveSummary := false
	if search != "" {
		r, e := a.soap(ctx, search, searchNS+"/GetRecordingSummary", `<s1:GetRecordingSummary xmlns:s1="`+searchNS+`"/>`)
		if e == nil && r.Summary != nil {
			haveSummary = true
			out.Count = r.Summary.Count
			out.From = archiveTime(r.Summary.From)
			out.Until = archiveTime(r.Summary.Until)
		} else if e != nil && endpoints[recordingNS] == "" {
			return out, e
		}
	}
	if endpoints[recordingNS] == "" {
		if haveSummary {
			return out, nil
		}
		return out, model.ErrUnsupported
	}
	r, err := a.soap(ctx, endpoints[recordingNS], recordingNS+"/GetRecordings", `<rec:GetRecordings xmlns:rec="`+recordingNS+`"/>`)
	if err != nil {
		if haveSummary {
			return out, nil
		}
		return out, err
	}
	out.Count = max(out.Count, len(r.RecordingItems))
	// Limit optional per-channel queries on large recorders. Tokens stay on the server.
	for i, item := range r.RecordingItems {
		if i >= 8 || ctx.Err() != nil {
			break
		}
		if item.Token == "" {
			continue
		}
		win := ArchiveWindow{Index: i + 1}
		if search != "" {
			info, e := a.soap(ctx, search, searchNS+"/GetRecordingInformation", `<q:GetRecordingInformation xmlns:q="`+searchNS+`"><q:RecordingToken>`+xmlEscape(item.Token)+`</q:RecordingToken></q:GetRecordingInformation>`)
			if e == nil && info.RecordingInformation != nil {
				win.From = archiveTime(info.RecordingInformation.From)
				win.Until = archiveTime(info.RecordingInformation.Until)
			}
		}
		out.Windows = append(out.Windows, win)
	}
	return out, nil
}

// ReplayArchive 只返回平台信令入口。实际回放时由 AnswerArchive 在服务端解析录像标识和设备地址。
func (a *ONVIFAdapter) ReplayArchive(ctx context.Context, index int) (string, error) {
	if index < 1 || index > 8 {
		return "", model.ErrUnsupported
	}
	return "/api/v1/devices/" + url.PathEscape(a.device.ID) + "/archive-play?index=" + strconv.Itoa(index), nil
}

func (a *ONVIFAdapter) AnswerArchive(ctx context.Context, index int, offer []byte) ([]byte, error) {
	return a.AnswerArchiveAt(ctx, index, offer, time.Time{})
}

func (a *ONVIFAdapter) AnswerArchiveAt(ctx context.Context, index int, offer []byte, start time.Time) ([]byte, error) {
	if index < 1 || index > 8 {
		return nil, model.ErrUnsupported
	}
	if a.nativeMedia == nil || a.dial == nil {
		return nil, media.ErrSource
	}
	key := "archive-" + strconv.Itoa(index)
	if !start.IsZero() {
		// 已经播放的会话位置不断前移，即使再次选择同一秒也要从指定时间开始。
		key += "-" + rand.Text()
	}
	stream, err := a.pool.Open(ctx, key, func(ctx context.Context) (*media.Input, error) {
		src, err := a.replayInput(ctx, index)
		if err != nil {
			return nil, err
		}
		return media.PullRTSPAt(ctx, src, a.dial, start)
	})
	if errors.Is(err, media.ErrReplayUnsupported) {
		return nil, model.ErrUnsupported
	}
	if errors.Is(err, media.ErrReplayRange) {
		return nil, model.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !start.IsZero() {
		return stream.AnswerExclusive(ctx, offer, a.preview)
	}
	return stream.Answer(ctx, offer, a.preview)
}

func (a *ONVIFAdapter) replayInput(ctx context.Context, index int) (string, error) {
	if index < 1 || index > 8 {
		return "", model.ErrUnsupported
	}
	endpoints, err := a.archiveServices(ctx)
	if err != nil {
		return "", err
	}
	if endpoints[recordingNS] == "" || endpoints[replayNS] == "" {
		return "", model.ErrUnsupported
	}
	recordings, err := a.soap(ctx, endpoints[recordingNS], recordingNS+"/GetRecordings", `<rec:GetRecordings xmlns:rec="`+recordingNS+`"/>`)
	if err != nil {
		return "", err
	}
	if len(recordings.RecordingItems) < index || recordings.RecordingItems[index-1].Token == "" {
		return "", model.ErrNotFound
	}
	token := xmlEscape(recordings.RecordingItems[index-1].Token)
	body := `<trp:GetReplayUri xmlns:trp="` + replayNS + `"><trp:StreamSetup><tt:Stream>RTP-Unicast</tt:Stream>` +
		`<tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport></trp:StreamSetup>` +
		`<trp:RecordingToken>` + token + `</trp:RecordingToken></trp:GetReplayUri>`
	resp, err := a.soap(ctx, endpoints[replayNS], replayNS+"/GetReplayUri", body)
	if err != nil {
		return "", err
	}
	// GetReplayUri 直接返回 Uri，部分固件沿用 GetStreamUri 的 MediaUri 包装。
	raw := strings.TrimSpace(resp.ReplayURI)
	if raw == "" {
		raw = strings.TrimSpace(resp.URI)
	}
	if raw == "" {
		return "", model.ErrUnsupported
	}
	uri, err := a.deviceURL(raw, true)
	if err != nil {
		return "", err
	}
	if a.username != "" && uri.User == nil {
		uri.User = url.UserPassword(a.username, a.password)
	}
	return uri.String(), nil
}
