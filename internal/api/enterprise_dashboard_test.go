package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/billing"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/calltasks"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
)

func TestEnterpriseDashboardScopesMetricsAndAccess(t *testing.T) {
	env := newResourceAPITest(t)
	require.NoError(t, env.db.AutoMigrate(&calltasks.Item{}, &callquality.Job{}, &callquality.Review{}, &callquality.EnterpriseAccess{}))
	env.server.callQuality = &callquality.Worker{DB: env.db}
	ledger, err := billing.New(env.db, time.Now)
	require.NoError(t, err)
	env.server.billing = ledger
	start := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC) // Dec 6 in Beijing.
	joined := start.Add(time.Hour)
	require.NoError(t, env.db.Create(&identity.Enterprise{ID: "one", Name: "First company", NameKey: "first company"}).Error)
	users := map[string]identity.User{
		"manager":        {ID: "m", Role: identity.RoleMember, EnterpriseRole: identity.EnterpriseAdmin, EnterpriseID: "one"},
		"employee":       {ID: "e", Role: identity.RoleMember, EnterpriseRole: identity.EnterpriseEmployee, EnterpriseID: "one"},
		"transfer":       {ID: "t", Role: identity.RoleMember, EnterpriseRole: identity.EnterpriseEmployee, EnterpriseID: "one", EnterpriseJoinedAt: &joined},
		"other-manager":  {ID: "n", Role: identity.RoleMember, EnterpriseRole: identity.EnterpriseAdmin, EnterpriseID: "two"},
		"other-employee": {ID: "o", Role: identity.RoleMember, EnterpriseRole: identity.EnterpriseEmployee, EnterpriseID: "two"},
		"platform":       {ID: "p", Role: identity.RoleAdmin},
	}
	for name, user := range users {
		user.Username, user.UsernameNormalized = name, name
		if name == "employee" {
			user.EnterpriseID, user.EnterpriseRole = "", ""
		}
		require.NoError(t, env.db.Create(&user).Error)
	}
	ended := start.Add(2 * time.Minute)
	for _, record := range []db.VoiceCallRecord{
		{CallID: "answered", UserID: "e", Direction: "outbound", StartedAt: start, AnsweredAt: &start, EndedAt: &ended, DurationSeconds: 120, RecordingName: "recorded.mp3"},
		{CallID: "missed", UserID: "e", Direction: "inbound", StartedAt: start, EndedAt: &ended, DurationSeconds: 14},
		{CallID: "ringing", UserID: "e", Direction: "outbound", StartedAt: start},
		{CallID: "outside", UserID: "e", Direction: "outbound", StartedAt: start.AddDate(0, 0, 1), EndedAt: &ended},
		{CallID: "foreign", UserID: "o", Direction: "outbound", StartedAt: start, AnsweredAt: &start, EndedAt: &ended, DurationSeconds: 999, RecordingName: "foreign.mp3"},
		{CallID: "before-transfer", UserID: "t", Direction: "outbound", StartedAt: start, EndedAt: &ended},
		{CallID: "after-transfer", UserID: "t", Direction: "outbound", StartedAt: joined, EndedAt: &ended},
	} {
		if record.CallID == "outside" || record.CallID == "after-transfer" {
			end := record.StartedAt.Add(time.Minute)
			record.EndedAt = &end
		}
		record.DeviceID, record.Status = "fixture", "ended"
		require.NoError(t, env.db.Create(&record).Error)
	}
	for _, item := range []calltasks.Item{
		{ID: "called", UserID: "e", EnterpriseID: "one", Date: "2026-12-06", AttemptedAt: &start},
		{ID: "pending", UserID: "e", EnterpriseID: "one", Date: "2026-12-06"},
		{ID: "previous-day", UserID: "e", EnterpriseID: "one", Date: "2026-12-05"},
		{ID: "old-enterprise", UserID: "t", EnterpriseID: "two", Date: "2026-12-06", CreatedAt: start},
	} {
		item.ExternalID, item.Phone = item.ID, "+12025550100"
		require.NoError(t, env.db.Create(&item).Error)
	}
	require.NoError(t, env.db.Create(&callquality.Job{CallID: "answered", EnterpriseID: "one", Status: callquality.Ready, TranscriptRevision: 2,
		Findings: []callquality.Finding{{RuleID: "first", Result: "suspected"}, {RuleID: "second", Result: "needs_review"}},
	}).Error)
	require.NoError(t, env.db.Create(&callquality.Job{CallID: "foreign", EnterpriseID: "two", Status: callquality.Ready}).Error)
	require.NoError(t, env.db.Create(&callquality.Review{CallID: "answered", RuleID: "first", TranscriptRevision: 2, Decision: "confirmed"}).Error)
	require.NoError(t, env.db.Create(&callquality.Review{CallID: "answered", RuleID: "second", TranscriptRevision: 1, Decision: "dismissed"}).Error)
	for _, charge := range []billing.CallCharge{
		{RequestID: "before-first-assignment", UserID: "e", Username: "employee", Month: "2026-12", StartedAt: &start, EndedAt: &ended, ChargeCents: 33},
		{RequestID: "before", UserID: "t", Username: "transfer", Month: "2026-12", StartedAt: &start, EndedAt: &ended, ChargeCents: 100},
		{RequestID: "after", UserID: "t", Username: "transfer", Month: "2026-12", StartedAt: &joined, EndedAt: &ended, ChargeCents: 75},
	} {
		require.NoError(t, env.db.Create(&charge).Error)
	}
	identityService := identity.NewServiceWithOptions(env.db, identity.Options{Now: func() time.Time { return start.AddDate(0, 0, 1) }})
	employee := users["employee"]
	assigned, err := identityService.UpdateUser(t.Context(), employee.ID, identity.UserPatch{EnterpriseID: &employee.EnterpriseID, EnterpriseRole: &employee.EnterpriseRole})
	require.NoError(t, err)
	require.Nil(t, assigned.EnterpriseJoinedAt)

	router := gin.New()
	api := router.Group("/api", func(c *gin.Context) {
		user := users[c.GetHeader("X-Test-Principal")]
		installPrincipal(c, identity.Principal{UserID: user.ID, Role: user.Role, EnterpriseID: user.EnterpriseID, EnterpriseRole: user.EnterpriseRole}, identity.WebSession{})
	}, env.server.memberRouteGuardMiddleware())
	env.server.registerEnterpriseRoutes(api)
	get := func(actor, path string, status int) []byte {
		t.Helper()
		response := resourceRequest(router, actor, http.MethodGet, path, "")
		require.Equal(t, status, response.Code, response.Body.String())
		return response.Body.Bytes()
	}
	const path = "/api/enterprise/dashboard?from=2026-12-06&to=2026-12-06"
	get("employee", path, http.StatusForbidden)
	get("platform", path, http.StatusForbidden)
	get("manager", "/api/enterprise/dashboard?from=2026-01-01&to=2026-12-06", http.StatusBadRequest)
	get("manager", path+"&direction=unknown", http.StatusBadRequest)

	readDashboard := func(actor, path string) (map[string]enterpriseDashboardRow, bool) {
		t.Helper()
		var payload struct {
			Employees      []enterpriseDashboardRow `json:"employees"`
			QualityEnabled bool                     `json:"quality_enabled"`
		}
		require.NoError(t, json.Unmarshal(get(actor, path, http.StatusOK), &payload))
		byID := make(map[string]enterpriseDashboardRow)
		for _, row := range payload.Employees {
			byID[row.ID] = row
		}
		return byID, payload.QualityEnabled
	}
	rows, enabled := readDashboard("manager", path+"&enterprise_id=two")
	require.False(t, enabled)
	require.Len(t, rows, 3)
	require.Equal(t, EnterpriseCallStats{Calls: 2, Answered: 1, Unanswered: 1, ConnectedSeconds: 120}, rows["e"].EnterpriseCallStats)
	require.Equal(t, EnterpriseTaskStats{Tasks: 2, TasksDialed: 1}, rows["e"].EnterpriseTaskStats)
	require.Equal(t, EnterpriseCallStats{Calls: 1, Unanswered: 1}, rows["t"].EnterpriseCallStats)
	require.Zero(t, rows["t"].Tasks)
	require.NoError(t, env.db.Create(&callquality.EnterpriseAccess{EnterpriseID: "one", Enabled: true}).Error)
	rows, enabled = readDashboard("manager", path+"&direction=outbound")
	require.True(t, enabled)
	require.Equal(t, EnterpriseCallStats{Calls: 1, Answered: 1, ConnectedSeconds: 120}, rows["e"].EnterpriseCallStats)
	require.Equal(t, EnterpriseQualityStats{QualityCalls: 1, QualityReady: 1, QualityPending: 1, QualityConfirmed: 1}, rows["e"].EnterpriseQualityStats)
	other, enabled := readDashboard("other-manager", path)
	require.False(t, enabled)
	require.Len(t, other, 2)
	require.EqualValues(t, 999, other["o"].ConnectedSeconds)
	require.NotContains(t, other, "e")
	invoice := get("manager", "/api/enterprise/billing?month=2026-12&user_id=t", http.StatusOK)
	require.Contains(t, string(invoice), `"usage_cents":75`)
	invoice = get("manager", "/api/enterprise/billing?month=2026-12&user_id=e", http.StatusOK)
	require.Contains(t, string(invoice), `"usage_cents":33`)
}
