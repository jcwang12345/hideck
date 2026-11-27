package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestPhoneServerDefaultsAndAddressNormalization(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("server:\n  port: 7575\nweb:\n  username: admin\n  password: secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Server.HTTPSEnabled || cfg.Server.Port != ":7575" || cfg.Server.HTTPSPort != ":7576" ||
		cfg.Server.WebRTCUDPAddress != ":7580" || cfg.Server.WebRTCPublicHost != "" ||
		cfg.Server.WebRTCPublicPort != 0 ||
		cfg.Server.TLSDataDir != "data/tls" {
		t.Fatalf("server defaults = %+v", cfg.Server)
	}
}

func TestWebRTCPublicPort(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := "server:\n  webrtc_public_port: 4390\nweb:\n  username: admin\n  password: secret\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.WebRTCPublicPort != 4390 {
		t.Fatalf("server.webrtc_public_port = %d", cfg.Server.WebRTCPublicPort)
	}
}

func TestRejectsInvalidWebRTCPublicPort(t *testing.T) {
	for _, port := range []int{-1, 65536} {
		t.Run(fmt.Sprint(port), func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			path := filepath.Join(t.TempDir(), "config.yaml")
			content := fmt.Sprintf("server:\n  webrtc_public_port: %d\nweb:\n  username: admin\n  password: secret\n", port)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("Load() accepted invalid public port")
			}
		})
	}
}

func TestWebRTCPublicHostEnvironmentOverride(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	t.Setenv("PROXY_SERVER_WEBRTC_PUBLIC_HOST", "hideck.example.com")
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("server:\n  port: 7575\nweb:\n  username: admin\n  password: secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.WebRTCPublicHost != "hideck.example.com" {
		t.Fatalf("server.webrtc_public_host = %q", cfg.Server.WebRTCPublicHost)
	}
}
