package protocol

import (
	"context"
	"net/http"
	"testing"

	"camera-hub/internal/model"
)

type registryAdapter struct{ device *model.Device }

func (a *registryAdapter) Device() *model.Device                       { return a.device }
func (a *registryAdapter) StreamURL(context.Context) (string, error)   { return "", model.ErrUnsupported }
func (a *registryAdapter) PTZ(context.Context, model.PTZCommand) error { return model.ErrUnsupported }
func (a *registryAdapter) Audio(context.Context, bool) error           { return model.ErrUnsupported }
func (a *registryAdapter) Talk(context.Context, bool) error            { return model.ErrUnsupported }
func (a *registryAdapter) Events(context.Context) (<-chan model.Event, error) {
	return nil, model.ErrUnsupported
}

func TestCustomAdapterFactoryRegistry(t *testing.T) {
	name := "vendor_test"
	err := RegisterCustomAdapterFactory(name, func(cfg model.DeviceConfig, _ *http.Client, _ *Go2RTCClient) (Adapter, error) {
		return &registryAdapter{device: newDevice(cfg)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		customFactories.Lock()
		delete(customFactories.items, name)
		customFactories.Unlock()
	})
	cfg := model.DeviceConfig{ID: "cam-1", Name: "私有协议测试", Protocol: model.Protocol(name), Enabled: true}
	a, err := NewAdapter(cfg, &http.Client{}, &Go2RTCClient{}, model.TranscodeConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.Device().Protocol != model.Protocol(name) {
		t.Fatalf("unexpected protocol: %s", a.Device().Protocol)
	}
}

func TestCustomAdapterFactoryRejectsBuiltInAndDuplicate(t *testing.T) {
	factory := func(model.DeviceConfig, *http.Client, *Go2RTCClient) (Adapter, error) { return nil, nil }
	if err := RegisterCustomAdapterFactory("rtsp", factory); err == nil {
		t.Fatal("built-in protocol was accepted")
	}
	name := "vendor_duplicate"
	if err := RegisterCustomAdapterFactory(name, factory); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		customFactories.Lock()
		delete(customFactories.items, name)
		customFactories.Unlock()
	})
	if err := RegisterCustomAdapterFactory(name, factory); err == nil {
		t.Fatal("duplicate protocol was accepted")
	}
}
