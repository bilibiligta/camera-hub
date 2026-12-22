package protocol

import (
	"camera-hub/internal/model"
	"context"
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
	t, err := time.Parse(time.RFC3339Nano, raw)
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
	if err != nil {
		return nil, err
	}
	endpoints := map[string]string{}
	for _, svc := range r.Services {
		switch svc.Namespace {
		case searchNS, recordingNS, replayNS:
			if u, e := a.deviceURL(svc.XAddr, false); e == nil {
				endpoints[svc.Namespace] = u.String()
			}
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
