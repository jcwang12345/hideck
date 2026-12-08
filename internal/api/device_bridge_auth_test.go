package api

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
)

func TestDeviceBridgeCredentialOnlyReadsLocalDeviceList(t *testing.T) {
	server, _ := newIdentityAPITestServer(t)
	server.pool = device.NewPool(config.GetConfig())
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "config.yaml")
	if loadDeviceBridgeCredential(configPath) != nil {
		t.Fatal("bridge credential enabled without a digest file")
	}
	token := deviceBridgeTokenPrefix + strings.Repeat("ab", sha256.Size)
	digest := sha256.Sum256([]byte(token))
	if err := os.WriteFile(filepath.Join(configDir, deviceBridgeDigestFile), []byte(hex.EncodeToString(digest[:])+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	server.deviceBridge = loadDeviceBridgeCredential(configPath)
	router := server.newRouter()
	adminToken, _ := loginIdentityAPI(t, router, "admin", "CorrectHorse9!")
	for _, tt := range []struct {
		name, method, path, peer, bearer string
		status                           int
	}{
		{"local", http.MethodGet, "/api/devices", "127.0.0.1:1234", token, http.StatusOK},
		{"ipv6 local", http.MethodGet, "/api/devices", "[::1]:1234", token, http.StatusOK},
		{"remote", http.MethodGet, "/api/devices", "192.0.2.1:1234", token, http.StatusUnauthorized},
		{"wrong token", http.MethodGet, "/api/devices", "127.0.0.1:1234", token[:len(token)-1] + "0", http.StatusUnauthorized},
		{"write", http.MethodPost, "/api/devices", "127.0.0.1:1234", token, http.StatusUnauthorized},
		{"session", http.MethodGet, "/api/auth/me", "127.0.0.1:1234", token, http.StatusUnauthorized},
		{"user still signed in", http.MethodGet, "/api/auth/me", "192.0.2.1:1234", adminToken, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			request := httptest.NewRequest(tt.method, tt.path, nil)
			request.RemoteAddr = tt.peer
			request.Header.Set("Authorization", "Bearer "+tt.bearer)
			request.Header.Set("X-Forwarded-For", "127.0.0.1")
			result := httptest.NewRecorder()
			router.ServeHTTP(result, request)
			if result.Code != tt.status {
				t.Errorf("status = %d, want %d", result.Code, tt.status)
			}
		})
	}
}
