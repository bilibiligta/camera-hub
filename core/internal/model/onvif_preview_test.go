package model

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadONVIFPreview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, setting := range []string{"", "    onvif_low_preview: true\n", "    onvif_low_preview: false\n"} {
		data := "devices:\n  - id: sample\n    protocol: onvif\n    onvif_profile: main\n" + setting
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path)
		if err != nil || len(cfg.Devices) != 1 || cfg.Devices[0].ONVIFProfile != "main" || cfg.Devices[0].ONVIFLowPreview != (setting == "    onvif_low_preview: true\n") {
			t.Fatal("ONVIF preview option was not loaded independently of the main profile")
		}
	}
}
