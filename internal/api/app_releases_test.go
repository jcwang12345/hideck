package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type apkDeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (r *apkDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.deadline = deadline
	return nil
}

func TestAndroidReleaseAccessAndDownload(t *testing.T) {
	t.Setenv(appAPKCDNBaseEnv, "")
	server, router, adminToken, memberToken := newFullMemberAccessTestServer(t)
	server.appReleaseDirectory = t.TempDir()
	const latest = "/api/app-releases/android/latest"
	const publish = "/api/admin/app-releases/android"

	send := func(method, path, token, content, byteRange string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(content))
		request.Header.Set("Content-Type", appAPKType)
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		if byteRange != "" {
			request.Header.Set("Range", byteRange)
		}
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, request)
		return reply
	}

	if reply := send(http.MethodGet, latest, "", "", ""); reply.Code != http.StatusOK || reply.Body.String() != `{"release":null}` {
		t.Fatalf("initial version endpoint: %d %s", reply.Code, reply.Body.String())
	}
	for token, status := range map[string]int{"": http.StatusUnauthorized, memberToken: http.StatusForbidden, adminToken: http.StatusBadRequest} {
		if reply := send(http.MethodPut, publish, token, "unexpected package", ""); reply.Code != status {
			t.Fatalf("invalid publish: %d, expected %d", reply.Code, status)
		}
	}

	id := "7-" + strings.Repeat("a", 64)
	url := "/api/app-releases/android/download/" + id
	path := filepath.Join(server.appReleaseDirectory, id+".apk")
	if err := os.WriteFile(path, []byte("fake archive for download"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveAndroidRelease(server.appReleaseDirectory, androidRelease{ID: id, VersionCode: 7, Download: url}); err != nil {
		t.Fatal(err)
	}
	if reply := send(http.MethodGet, latest, "", "", ""); reply.Code != http.StatusOK || !strings.Contains(reply.Body.String(), url) || reply.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("published version endpoint: %d %s", reply.Code, reply.Body.String())
	}
	t.Setenv(appAPKCDNBaseEnv, "https://apk.example.com/android/")
	cdnURL := "https://apk.example.com/android/" + id + ".apk"
	if reply := send(http.MethodGet, latest, "", "", ""); reply.Code != http.StatusOK || !strings.Contains(reply.Body.String(), cdnURL) || reply.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("CDN version endpoint: %d %s", reply.Code, reply.Body.String())
	}
	t.Setenv(appAPKCDNBaseEnv, "http://apk.example.com/android/")
	if reply := send(http.MethodGet, latest, "", "", ""); reply.Code != http.StatusOK || !strings.Contains(reply.Body.String(), url) {
		t.Fatalf("invalid CDN falls back to origin: %d %s", reply.Code, reply.Body.String())
	}
	if reply := send(http.MethodGet, url, "", "", "bytes=0-3"); reply.Code != http.StatusPartialContent || reply.Body.String() != "fake" || reply.Header().Get("Content-Type") != appAPKType {
		t.Fatalf("APK byte range: %d %s", reply.Code, reply.Body.String())
	} else if name := reply.Header().Get("Content-Disposition"); name != `attachment; filename="sky-card-Android-7.apk"` {
		t.Fatalf("APK download name: %s", name)
	}
	if reply := send(http.MethodGet, "/api/app-releases/android/download/latest.json", "", "", ""); reply.Code != http.StatusNotFound {
		t.Fatalf("non-APK download accepted: %d", reply.Code)
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		request := httptest.NewRequest(method, url, nil)
		reply := &apkDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		before := time.Now()
		router.ServeHTTP(reply, request)
		if reply.Code != http.StatusOK {
			t.Fatalf("%s APK status: %d", method, reply.Code)
		}
		if method == http.MethodGet {
			if reply.deadline.Before(before.Add(appAPKWriteTimeout)) || reply.Body.String() != "fake archive for download" {
				t.Fatalf("APK body or write deadline is incorrect: %q, %v", reply.Body.String(), reply.deadline)
			}
		} else if !reply.deadline.IsZero() || reply.Body.Len() != 0 {
			t.Fatalf("HEAD unexpectedly changed the write deadline or sent a body: %v, %q", reply.deadline, reply.Body.String())
		}
	}
}
