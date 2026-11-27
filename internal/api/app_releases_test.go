package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAndroidReleaseAccessAndDownload(t *testing.T) {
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
	if reply := send(http.MethodGet, url, "", "", "bytes=0-3"); reply.Code != http.StatusPartialContent || reply.Body.String() != "fake" || reply.Header().Get("Content-Type") != appAPKType {
		t.Fatalf("APK byte range: %d %s", reply.Code, reply.Body.String())
	} else if name := reply.Header().Get("Content-Disposition"); name != `attachment; filename="sky-card-Android-7.apk"` {
		t.Fatalf("APK download name: %s", name)
	}
	if reply := send(http.MethodGet, "/api/app-releases/android/download/latest.json", "", "", ""); reply.Code != http.StatusNotFound {
		t.Fatalf("non-APK download accepted: %d", reply.Code)
	}
}
