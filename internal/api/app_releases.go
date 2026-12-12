package api

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shogo82148/androidbinary"
	"github.com/yibaiba/hideck/pkg/logger"
)

const (
	androidApplicationID      = "com.ljazg.hideck.hideck_mobile"
	androidPilotApplicationID = androidApplicationID + ".cloudsim"
	maxAPKBytes               = 200 << 20
	appAPKType                = "application/vnd.android.package-archive"
	appAPKWriteTimeout        = 20 * time.Minute
	appAPKCDNBaseEnv          = "SKY_CARD_APK_CDN_BASE_URL"
)

var appReleaseID = regexp.MustCompile(`^[1-9][0-9]{0,9}-[0-9a-f]{64}$`)
var appVersionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,63}$`)

type androidRelease struct {
	ID          string    `json:"id"`
	VersionName string    `json:"version_name"`
	VersionCode int64     `json:"version_code"`
	Size        int64     `json:"size"`
	SHA256      string    `json:"sha256"`
	Notes       string    `json:"notes"`
	PublishedAt time.Time `json:"published_at"`
	Download    string    `json:"download_url"`
}

func (release androidRelease) forDownload() androidRelease {
	if !appReleaseID.MatchString(release.ID) {
		return release
	}
	base, err := url.Parse(strings.TrimSpace(os.Getenv(appAPKCDNBaseEnv)))
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil ||
		base.Opaque != "" || base.ForceQuery || base.RawQuery != "" || base.Fragment != "" {
		return release
	}
	release.Download = base.JoinPath(release.ID + ".apk").String()
	return release
}

func (s *Server) appReleaseDir() string {
	if s.appReleaseDirectory != "" {
		return s.appReleaseDirectory
	}
	return filepath.Join("data", "app-releases", "android")
}

func readAndroidRelease(dir string) (*androidRelease, error) {
	content, err := os.ReadFile(filepath.Join(dir, "latest.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var release androidRelease
	if err := json.Unmarshal(content, &release); err != nil {
		return nil, err
	}
	return &release, nil
}

func (s *Server) handleLatestAndroidRelease(c *gin.Context) {
	release, err := readAndroidRelease(s.appReleaseDir())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "读取 App 版本失败"})
		return
	}
	if release != nil {
		advertised := release.forDownload()
		release = &advertised
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"release": release})
}

func (s *Server) handleDownloadAndroidAPK(c *gin.Context) {
	id := c.Param("id")
	if !appReleaseID.MatchString(id) {
		c.Status(http.StatusNotFound)
		return
	}
	file, err := os.Open(filepath.Join(s.appReleaseDir(), id+".apk"))
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		c.Status(http.StatusNotFound)
		return
	}
	filename := "sky-card-Android-" + strings.SplitN(id, "-", 2)[0] + ".apk"
	c.Header("Content-Type", appAPKType)
	c.Header("Content-Disposition", `attachment; filename="`+filename+`"`)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "public, max-age=86400, immutable")
	c.Header("ETag", `"`+id+`"`)
	// A full APK can take several minutes on a slow connection.
	if c.Request.Method == http.MethodGet {
		controller := http.NewResponseController(c.Writer)
		if err := controller.SetWriteDeadline(time.Now().Add(appAPKWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			logger.Warn("设置 APK 下载写入超时失败", "err", err)
		}
	}
	http.ServeContent(c.Writer, c.Request, filename, info.ModTime(), file)
}

func readAndroidAPKVersion(file io.ReaderAt, size int64) (string, int64, error) {
	archive, err := zip.NewReader(file, size)
	if err != nil {
		return "", 0, err
	}
	manifest, err := archive.Open("AndroidManifest.xml")
	if err != nil {
		return "", 0, err
	}
	defer manifest.Close()
	const maxManifestSize = 128 << 10
	data, err := io.ReadAll(io.LimitReader(manifest, maxManifestSize+1))
	if err != nil || len(data) > maxManifestSize || !boundedAPKManifest(data) {
		return "", 0, errors.New("invalid APK manifest size")
	}
	binaryXML, err := androidbinary.NewXMLFile(bytes.NewReader(data))
	if err != nil {
		return "", 0, err
	}
	var meta struct {
		XMLName     xml.Name `xml:"manifest"`
		Package     string   `xml:"package,attr"`
		Split       string   `xml:"split,attr"`
		VersionName string   `xml:"http://schemas.android.com/apk/res/android versionName,attr"`
		VersionCode string   `xml:"http://schemas.android.com/apk/res/android versionCode,attr"`
	}
	if err := xml.NewDecoder(binaryXML.Reader()).Decode(&meta); err != nil {
		return "", 0, err
	}
	code, err := strconv.ParseInt(meta.VersionCode, 10, 32)
	supportedPackage := meta.Package == androidApplicationID || meta.Package == androidPilotApplicationID
	if err != nil || code <= 0 || !supportedPackage || meta.Split != "" || !appVersionName.MatchString(meta.VersionName) {
		return "", 0, errors.New("invalid sky-card package or version")
	}
	return meta.VersionName, code, nil
}

// Check chunk boundaries and string-pool allocation sizes before the XML decoder
// processes an uploaded package.
func boundedAPKManifest(data []byte) bool {
	u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	if len(data) < 8 || u16(data) != 3 || u16(data[2:]) != 8 || int(u32(data[4:])) != len(data) {
		return false
	}
	for start := 8; start < len(data); {
		remaining := data[start:]
		if len(remaining) < 8 {
			return false
		}
		header, size := int(u16(remaining[2:])), int(u32(remaining[4:]))
		if header < 8 || size < header || size > len(remaining) {
			return false
		}
		if u16(remaining) == 1 && !boundedAPKStringPool(remaining[:size], header) {
			return false
		}
		start += size
	}
	return true
}

func boundedAPKStringPool(chunk []byte, header int) bool {
	u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	if header != 28 {
		return false
	}
	strings, styles := int64(u32(chunk[8:])), int64(u32(chunk[12:]))
	start := int64(u32(chunk[20:]))
	if strings > 4096 || styles != 0 || start < int64(header)+4*strings || start > int64(len(chunk)) {
		return false
	}
	isUTF8 := u32(chunk[16:])&0x100 != 0
	for i := int64(0); i < strings; i++ {
		offset := start + int64(u32(chunk[int64(header)+4*i:]))
		if offset+2 > int64(len(chunk)) {
			return false
		}
		encoded := chunk[offset:]
		if isUTF8 {
			firstLengthBytes := 1 + int(encoded[0]>>7)
			if firstLengthBytes >= len(encoded) {
				return false
			}
			byteLength := int(encoded[firstLengthBytes])
			lengthBytes := 1
			if byteLength >= 128 {
				lengthBytes++
				if firstLengthBytes+lengthBytes > len(encoded) {
					return false
				}
				byteLength = ((byteLength & 127) << 8) | int(encoded[firstLengthBytes+1])
			}
			if byteLength > 4096 || firstLengthBytes+lengthBytes+byteLength > len(encoded) {
				return false
			}
		} else {
			units := int(u16(encoded))
			if units > 4096 || 2+2*units > len(encoded) {
				return false
			}
		}
	}
	return true
}

func (s *Server) handlePublishAndroidRelease(c *gin.Context) {
	if c.ContentType() != appAPKType {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"message": "请选择 Android APK"})
		return
	}
	notes := strings.TrimSpace(c.Query("notes"))
	if len([]rune(notes)) > 500 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "更新说明最多 500 字"})
		return
	}
	if c.Request.ContentLength > maxAPKBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"message": "APK 最大为 200 MB"})
		return
	}

	dir := s.appReleaseDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		appReleaseStorageError(c, err)
		return
	}
	file, err := os.CreateTemp(dir, ".upload-*.apk")
	if err != nil {
		appReleaseStorageError(c, err)
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()
	hash := sha256.New()
	body := http.MaxBytesReader(c.Writer, c.Request.Body, maxAPKBytes)
	size, err := io.Copy(io.MultiWriter(file, hash), body)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"message": "APK 最大为 200 MB"})
		} else if c.Request.Context().Err() == nil {
			appReleaseStorageError(c, err)
		}
		return
	}
	name, code, err := readAndroidAPKVersion(file, size)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "无法读取 sky-card APK，请上传完整的 Android 安装包"})
		return
	}
	if err := file.Sync(); err != nil {
		appReleaseStorageError(c, err)
		return
	}
	if err := file.Close(); err != nil {
		appReleaseStorageError(c, err)
		return
	}

	s.appReleaseMu.Lock()
	defer s.appReleaseMu.Unlock()
	previous, err := readAndroidRelease(dir)
	if err != nil {
		appReleaseStorageError(c, err)
		return
	}
	if previous != nil && code <= previous.VersionCode {
		c.JSON(http.StatusConflict, gin.H{"message": "安装包版本号必须高于当前已发布版本"})
		return
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	id := fmt.Sprintf("%d-%s", code, digest)
	release := androidRelease{ID: id, VersionName: name, VersionCode: code, Size: size,
		SHA256: digest, Notes: notes, PublishedAt: time.Now().UTC(), Download: "/api/app-releases/android/download/" + id}
	path := filepath.Join(dir, id+".apk")
	if err := os.Rename(file.Name(), path); err != nil {
		appReleaseStorageError(c, err)
		return
	}
	if err := saveAndroidRelease(dir, release); err != nil {
		_ = os.Remove(path)
		appReleaseStorageError(c, err)
		return
	}
	// Keep one previous APK for App sessions that discovered it before publication.
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			stem := strings.TrimSuffix(entry.Name(), ".apk")
			if strings.HasSuffix(entry.Name(), ".apk") && appReleaseID.MatchString(stem) &&
				stem != id && (previous == nil || stem != previous.ID) {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
	}
	c.JSON(http.StatusCreated, gin.H{"release": release.forDownload()})
}

func saveAndroidRelease(dir string, release androidRelease) error {
	manifest, err := os.CreateTemp(dir, ".manifest-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(manifest.Name())
	defer manifest.Close()
	if err := json.NewEncoder(manifest).Encode(release); err != nil {
		return err
	}
	if err := manifest.Sync(); err != nil {
		return err
	}
	if err := manifest.Close(); err != nil {
		return err
	}
	return os.Rename(manifest.Name(), filepath.Join(dir, "latest.json"))
}

func appReleaseStorageError(c *gin.Context, err error) {
	_ = c.Error(err)
	c.JSON(http.StatusInternalServerError, gin.H{"message": "保存 App 版本失败，请检查服务器存储"})
}
