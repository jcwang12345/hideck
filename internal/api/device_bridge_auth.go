package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/pkg/logger"
)

const (
	deviceBridgeDigestFile  = "device-bridge-token.sha256"
	deviceBridgeTokenPrefix = "hdb1_"
)

type deviceBridgeCredential [sha256.Size]byte

func loadDeviceBridgeCredential(configPath string) *deviceBridgeCredential {
	path := filepath.Join(filepath.Dir(configPath), deviceBridgeDigestFile)
	encoded, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		logger.Warn("读取本地设备桥接凭据失败", "err", err)
		return nil
	}
	digest, err := hex.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil || len(digest) != sha256.Size {
		logger.Warn("本地设备桥接凭据摘要格式错误")
		return nil
	}
	credential := deviceBridgeCredential(digest)
	return &credential
}

func (d *deviceBridgeCredential) allowsDeviceList(c *gin.Context, token string) bool {
	if d == nil || c.Request.Method != http.MethodGet || c.FullPath() != "/api/devices" ||
		!strings.HasPrefix(token, deviceBridgeTokenPrefix) || len(token) != len(deviceBridgeTokenPrefix)+sha256.Size*2 {
		return false
	}
	// Only trust the actual connection peer, never forwarded IP headers.
	peer, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err != nil || !net.ParseIP(peer).IsLoopback() {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(digest[:], d[:]) == 1
}
