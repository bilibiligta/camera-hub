package protocol

import (
	"camera-hub/internal/model"
	"testing"
)

func TestIndependentONVIFMedia(t *testing.T) {
	cfg := model.DeviceConfig{ID: "mixed", Protocol: model.ProtocolONVIF, ONVIFVideo: "rtsp", ONVIFEndpoint: "192.0.2.50:8899", Username: "control", Password: "control-only", RTSPURL: "rtsp://media:example@192.0.2.50/main"}
	a := NewONVIFAdapter(cfg, nil, nil)
	src, err := a.SourceURL(t.Context())
	if err != nil || src != cfg.RTSPURL || a.endpoint.String() != "http://192.0.2.50:8899/onvif/device_service" {
		t.Fatal("mixed mode or endpoint mismatch")
	}
}
