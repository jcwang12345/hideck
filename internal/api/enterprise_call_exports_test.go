package api

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
)

func TestEnterpriseCallDownloadsEnforceScopeAndExportFiles(t *testing.T) {
	env := newResourceAPITest(t)
	start := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)
	joined := start.Add(time.Hour)
	end := start.Add(2 * time.Hour)
	users := map[string]identity.User{
		"manager":  {ID: "m", Role: identity.RoleMember, EnterpriseID: "one", EnterpriseRole: identity.EnterpriseAdmin},
		"first":    {ID: "a", Role: identity.RoleMember, EnterpriseID: "one", EnterpriseRole: identity.EnterpriseEmployee, DepartmentID: "child"},
		"transfer": {ID: "b", Role: identity.RoleMember, EnterpriseID: "one", EnterpriseRole: identity.EnterpriseEmployee, EnterpriseJoinedAt: &joined},
		"foreign":  {ID: "c", Role: identity.RoleMember, EnterpriseID: "two", EnterpriseRole: identity.EnterpriseEmployee, DepartmentID: "foreign-dept"},
		"platform": {ID: env.admin.ID, Role: identity.RoleAdmin},
	}
	for name, user := range users {
		if name == "platform" {
			continue
		}
		user.Username, user.UsernameNormalized = name, name
		require.NoError(t, env.db.Create(&user).Error)
	}
	for _, department := range []identity.Department{
		{ID: "parent", EnterpriseID: "one", Name: "运营部", NameKey: "运营部"},
		{ID: "child", EnterpriseID: "one", ParentID: "parent", Name: "一组", NameKey: "一组"},
		{ID: "foreign-dept", EnterpriseID: "two", Name: "其他企业", NameKey: "其他企业"},
	} {
		require.NoError(t, env.db.Create(&department).Error)
	}
	for _, row := range []db.VoiceCallRecord{
		{CallID: "first-call", UserID: "a", StartedAt: start, AnsweredAt: &start, DurationSeconds: 42, RecordingName: "call_first.mp3", Peer: "=danger", SourceNumber: "+12025550123"},
		{CallID: "after-transfer", UserID: "b", StartedAt: joined, AnsweredAt: &joined, RecordingName: "call_after.mp3"},
		{CallID: "before-transfer", UserID: "b", StartedAt: start, AnsweredAt: &start, RecordingName: "call_before.mp3"},
		{CallID: "foreign-call", UserID: "c", StartedAt: start, AnsweredAt: &start, RecordingName: "call_foreign.mp3"},
		{CallID: "previous-day", UserID: "a", StartedAt: start.Add(-time.Second), RecordingName: "call_previous.mp3"},
		{CallID: "missing", UserID: "a", StartedAt: start, RecordingName: "call_missing.mp3"},
		{CallID: "outside-file", UserID: "a", StartedAt: start, RecordingName: "call_outside.mp3"},
		{CallID: "not-placed", UserID: "a", StartedAt: start, DurationSeconds: 15, OutcomeKind: phone.OutcomeNotPlaced},
	} {
		row.DeviceID, row.Direction, row.EndedAt = "test", "outbound", &end
		row.Status = phone.StatusCompleted
		if row.OutcomeKind != "" {
			row.Status, row.Direction = phone.StatusFailed, "inbound"
		}
		require.NoError(t, env.db.Create(&row).Error)
	}
	recordings := t.TempDir()
	for name, content := range map[string]string{
		"call_first.mp3": "first recording", "call_after.mp3": "transferred employee",
		"call_before.mp3": "old enterprise", "call_foreign.mp3": "another enterprise",
		"call_previous.mp3": "out of date range",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(recordings, name), []byte(content), 0600))
	}
	outside := filepath.Join(t.TempDir(), "outside.mp3")
	require.NoError(t, os.WriteFile(outside, []byte("outside recordings directory"), 0600))
	require.NoError(t, os.Symlink(outside, filepath.Join(recordings, "call_outside.mp3")))
	env.server.SetVoiceRecordingDirectory(recordings)
	router := gin.New()
	api := router.Group("/api", func(c *gin.Context) {
		user := users[c.GetHeader("X-Test-Principal")]
		installPrincipal(c, identity.Principal{
			UserID: user.ID, Role: user.Role, EnterpriseID: user.EnterpriseID, EnterpriseRole: user.EnterpriseRole,
		}, identity.WebSession{})
	}, env.server.memberRouteGuardMiddleware())
	env.server.registerEnterpriseRoutes(api)
	query := "?from=2026-12-06&to=2026-12-06"
	calls := "/api/enterprise/call-records/export" + query
	audio := "/api/enterprise/recordings/export" + query

	for _, path := range []string{calls, audio} {
		for _, role := range []string{"first", "platform"} {
			require.Equal(t, http.StatusForbidden, resourceRequest(router, role, http.MethodGet, path, "").Code)
		}
		require.Equal(t, http.StatusNotFound, resourceRequest(router, "manager", http.MethodGet, path+"&user_id=c", "").Code)
		require.Equal(t, http.StatusNotFound, resourceRequest(router, "manager", http.MethodGet, path+"&department_id=foreign-dept", "").Code)
	}
	csvReply := resourceRequest(router, "manager", http.MethodGet, calls+"&user_id=a&user_id=b&user_id=a&enterprise_id=two", "")
	require.Equal(t, http.StatusOK, csvReply.Code, csvReply.Body.String())
	require.Equal(t, "private, no-store", csvReply.Header().Get("Cache-Control"))
	require.Contains(t, csvReply.Header().Get("Content-Disposition"), ".csv")
	readCSV := func(data string) map[string][]string {
		t.Helper()
		require.True(t, strings.HasPrefix(data, "\uFEFF"))
		rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(data, "\uFEFF"))).ReadAll()
		require.NoError(t, err)
		require.Equal(t, "通话 ID", rows[0][0])
		byCall := make(map[string][]string, len(rows)-1)
		for _, row := range rows[1:] {
			byCall[row[0]] = row
		}
		return byCall
	}
	csvRows := readCSV(csvReply.Body.String())
	require.Len(t, csvRows, 5)
	require.Equal(t, []string{"first-call", "first", "一组", "2026-12-06 00:00:00", "呼出", "'+12025550123", "'=danger", "已完成", "42", "有记录"}, csvRows["first-call"])
	require.Equal(t, []string{"未拨出", "0", "无"}, csvRows["not-placed"][7:])
	require.NotContains(t, csvRows, "before-transfer")
	require.NotContains(t, csvRows, "foreign-call")
	require.NotContains(t, csvRows, "previous-day")
	departmentReply := resourceRequest(router, "manager", http.MethodGet, calls+"&department_id=parent&direction=inbound", "")
	require.Equal(t, http.StatusOK, departmentReply.Code)
	require.Len(t, readCSV(departmentReply.Body.String()), 1)
	require.Contains(t, readCSV(departmentReply.Body.String()), "not-placed")

	zipReply := resourceRequest(router, "manager", http.MethodGet, audio, "")
	require.Equal(t, http.StatusOK, zipReply.Code, zipReply.Body.String())
	require.Equal(t, "application/zip", zipReply.Header().Get("Content-Type"))
	bundle, err := zip.NewReader(bytes.NewReader(zipReply.Body.Bytes()), int64(zipReply.Body.Len()))
	require.NoError(t, err)
	require.Len(t, bundle.File, 3)
	files := make(map[string]string)
	for _, entry := range bundle.File {
		file, err := entry.Open()
		require.NoError(t, err)
		contents, err := io.ReadAll(file)
		require.NoError(t, err)
		require.NoError(t, file.Close())
		files[entry.Name] = string(contents)
	}
	manifest := readCSV(files["recordings.csv"])
	require.Len(t, manifest, 4)
	require.Equal(t, "first recording", files[manifest["first-call"][10]])
	require.Equal(t, "transferred employee", files[manifest["after-transfer"][10]])
	require.Equal(t, []string{"文件不可用", ""}, manifest["missing"][9:])
	require.Equal(t, []string{"文件不可用", ""}, manifest["outside-file"][9:])
	require.Equal(t, http.StatusNotFound, resourceRequest(router, "manager", http.MethodGet, audio+"&direction=inbound", "").Code)

	const durationFilter = "&duration_gt_10=true"
	filteredCSV := resourceRequest(router, "manager", http.MethodGet, calls+durationFilter, "")
	require.Equal(t, http.StatusOK, filteredCSV.Code)
	require.Equal(t, map[string][]string{"first-call": csvRows["first-call"]}, readCSV(filteredCSV.Body.String()))

	filteredZIP := resourceRequest(router, "manager", http.MethodGet, audio+durationFilter, "")
	require.Equal(t, http.StatusOK, filteredZIP.Code)
	filteredBundle, err := zip.NewReader(bytes.NewReader(filteredZIP.Body.Bytes()), int64(filteredZIP.Body.Len()))
	require.NoError(t, err)
	require.Len(t, filteredBundle.File, 2)
	manifestFile, err := filteredBundle.Open("recordings.csv")
	require.NoError(t, err)
	filteredManifest, err := io.ReadAll(manifestFile)
	require.NoError(t, err)
	require.NoError(t, manifestFile.Close())
	require.Equal(t, map[string][]string{"first-call": manifest["first-call"]}, readCSV(string(filteredManifest)))

	require.NoError(t, env.db.Model(&identity.User{}).Where("id = ?", "m").Update("enterprise_role", identity.EnterpriseEmployee).Error)
	require.Equal(t, http.StatusForbidden, resourceRequest(router, "manager", http.MethodGet, calls, "").Code)
	require.Equal(t, http.StatusForbidden, resourceRequest(router, "manager", http.MethodGet, audio, "").Code)
}
