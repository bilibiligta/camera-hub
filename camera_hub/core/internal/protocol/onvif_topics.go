package protocol

import (
	"camera-hub/internal/model"
	"context"
	"encoding/xml"
	"slices"
	"time"
)

const getEventProperties = eventsNS + "/EventPortType/GetEventPropertiesRequest"

// 只保留平台能识别的主题枚举，不缓存设备返回的原始 XML 或地址。
type eventTopics []model.EventType

func (topics *eventTopics) UnmarshalXML(d *xml.Decoder, root xml.StartElement) error {
	depth := 1
	for depth > 0 {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch v := tok.(type) {
		case xml.StartElement:
			if v.Name.Local == "MessageDescription" || v.Name.Local == "SimpleItemDescription" {
				if err := d.Skip(); err != nil {
					return err
				}
				continue
			}
			depth++
			if kind := mapONVIFTopic(v.Name.Local); kind != "" && !slices.Contains(*topics, kind) {
				*topics = append(*topics, kind)
			}
		case xml.EndElement:
			depth--
		}
	}
	slices.Sort(*topics)
	return nil
}

func (a *ONVIFAdapter) discoverEventTopics(ctx context.Context, endpoint string, attempt *subscriptionAttempt) {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := a.soap(probe, endpoint, getEventProperties, `<tev:GetEventProperties/>`)
	if err == nil {
		attempt.topics.Store(&resp.TopicSet)
	}
}

func (a *ONVIFAdapter) EventTopics() []model.EventType {
	if attempt := a.current.Load(); attempt != nil && attempt.phase.Load() != stopped {
		if topics := attempt.topics.Load(); topics != nil {
			return slices.Clone(*topics)
		}
	}
	return nil
}
