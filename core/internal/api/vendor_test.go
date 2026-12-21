package api

import (
	"camera-hub/internal/model"
	"camera-hub/internal/protocol"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestRegisteredVendorLifecycle(t *testing.T) {
	const vendor model.Protocol = "example_vendor"
	if !vendor.Valid() {
		if err := protocol.RegisterCustomAdapterFactory(string(vendor), func(cfg model.DeviceConfig, _ *http.Client, relay *protocol.Go2RTCClient) (protocol.Adapter, error) {
			return protocol.NewRTSPAdapter(cfg, relay), nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if !vendor.SupportsEventSubscription() || !vendor.Valid() || model.Protocol("unknown_vendor").Valid() || model.Protocol("EXAMPLE_VENDOR").Valid() {
		t.Fatal("invalid registry lookup")
	}
	server, auth, dir := newTestServer(t)
	header := adminHeader(t, auth)
	file := filepath.Join(dir, "example.yaml")
	if err := os.WriteFile(file, []byte("devices:\n  - id: sample\n    protocol: example_vendor\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := model.LoadConfig(file); err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/devices"
	check := func(method, path, body string, want int) {
		t.Helper()
		r := doRequest(t, server, method, path, header, body)
		if r.Code != want {
			t.Fatalf("%s %d %s", method, r.Code, r.Body.String())
		}
	}
	check("POST", base, `{"name":"example","protocol":"example_vendor","enabled":false}`, 201)
	id := server.hub.Devices()[0].ID
	check("PUT", base+"/"+id, `{"name":"renamed","protocol":"example_vendor","enabled":false}`, 200)
	cfg := model.DefaultConfig()
	cfg.DevicesFile = filepath.Join(dir, "devices.json")
	cfg.SettingsFile = filepath.Join(dir, "settings.json")
	cfg.Go2RTC.APIURL = ""
	hub, err := NewHub(cfg, NoopPublisher{})
	if err != nil {
		t.Fatal(err)
	}
	devices := hub.Devices()
	if len(devices) != 1 || devices[0].Name != "renamed" || devices[0].Protocol != vendor {
		t.Fatal("reload failed")
	}
	check("DELETE", base+"/"+id, "", 200)
}
