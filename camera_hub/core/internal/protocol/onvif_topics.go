package protocol

import (
	"camera-hub/internal/model"
	"context"
	"encoding/xml"
	"errors"
	"slices"
	"strings"
	"time"
)

const getEventProperties = eventsNS + "/EventPortType/GetEventPropertiesRequest"

// 只保留平台能识别的主题枚举，不缓存设备返回的原始 XML 或地址。
type eventTopics []model.EventType

func (topics *eventTopics) UnmarshalXML(d *xml.Decoder, root xml.StartElement) error {
	depth := 1
	pendingMotion := false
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
			// 容器不能代替 Motion 子主题，单独发布的叶节点仍按原方式识别。
			pendingMotion = strings.EqualFold(v.Name.Local, "CellMotionDetector")
			if pendingMotion {
				continue
			}
			if kind := mapONVIFTopic(v.Name.Local); kind != "" && !slices.Contains(*topics, kind) {
				*topics = append(*topics, kind)
			}
		case xml.EndElement:
			if pendingMotion && !slices.Contains(*topics, model.EventMotion) {
				*topics = append(*topics, model.EventMotion)
			}
			pendingMotion = false
			depth--
		}
	}
	slices.Sort(*topics)
	return nil
}

// discoverEventTopics 返回是否已完成能力探测。临时错误保留 false，以便重连时重试。
func (a *ONVIFAdapter) discoverEventTopics(ctx context.Context, endpoint string, attempt *subscriptionAttempt) bool {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := a.soap(probe, endpoint, getEventProperties, `<tev:GetEventProperties/>`)
	if err == nil {
		attempt.topics.Store(&resp.TopicSet)
		return true
	}
	return errors.Is(err, model.ErrUnsupported)
}

func (a *ONVIFAdapter) EventTopics() []model.EventType {
	if attempt := a.current.Load(); attempt != nil && attempt.phase.Load() != stopped {
		if topics := attempt.topics.Load(); topics != nil {
			return slices.Clone(*topics)
		}
	}
	return nil
}
