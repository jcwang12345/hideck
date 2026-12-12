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
	"github.com/yibaiba/hideck/internal/phone"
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
		{CallID: "previous", UserID: "e", Direction: "outbound", StartedAt: start.Add(-time.Minute), EndedAt: &ended},
		{CallID: "previous-inbound", UserID: "e", Direction: "inbound", StartedAt: start.Add(-time.Minute), EndedAt: &ended},
		{CallID: "answered", UserID: "e", Direction: "outbound", StartedAt: start, AnsweredAt: &start, EndedAt: &ended, DurationSeconds: 120, RecordingName: "recorded.mp3"},
		{CallID: "missed", UserID: "e", Direction: "inbound", StartedAt: start, EndedAt: &ended, DurationSeconds: 14},
		{CallID: "blocked", UserID: "e", Direction: "outbound", StartedAt: start, EndedAt: &ended, OutcomeKind: phone.OutcomeNotPlaced},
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

	employeeHistoryPath := "/api/enterprise/users/e/call-records?from=2026-12-06&to=2026-12-06"
	get("employee", employeeHistoryPath, http.StatusForbidden)
	get("platform", employeeHistoryPath, http.StatusForbidden)
	get("other-manager", employeeHistoryPath, http.StatusNotFound)
	get("manager", employeeHistoryPath+"&offset=-1", http.StatusBadRequest)
	readHistory := func(url string) []enterpriseEmployeeCall {
		t.Helper()
		var payload struct {
			Records []enterpriseEmployeeCall `json:"call_records"`
		}
		require.NoError(t, json.Unmarshal(get("manager", url, http.StatusOK), &payload))
		return payload.Records
	}
	records := readHistory(employeeHistoryPath + "&direction=outbound")
	require.Len(t, records, 2)
	require.Equal(t, "blocked", records[0].CallID)
	require.Equal(t, string(phone.OutcomeNotPlaced), records[0].OutcomeKind)
	require.Equal(t, "answered", records[1].CallID)
	require.Equal(t, int64(120), records[1].DurationSeconds)
	records = readHistory(employeeHistoryPath + "&direction=inbound")
	require.Len(t, records, 1)
	require.Equal(t, "missed", records[0].CallID)
	require.False(t, records[0].Answered)
	require.Zero(t, records[0].DurationSeconds)
	records = readHistory("/api/enterprise/users/t/call-records?from=2026-12-06&to=2026-12-06")
	require.Len(t, records, 1)
	require.Equal(t, "after-transfer", records[0].CallID)
	require.Empty(t, readHistory(employeeHistoryPath+"&offset=50"))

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
	department, err := identityService.SaveDepartment(t.Context(), "one", "", "", "Operations")
	require.NoError(t, err)
	child, err := identityService.SaveDepartment(t.Context(), "one", "", department.ID, "Support")
	require.NoError(t, err)
	grandchild, err := identityService.SaveDepartment(t.Context(), "one", "", child.ID, "Team A")
	require.NoError(t, err)
	_, err = identityService.UpdateUser(t.Context(), employee.ID, identity.UserPatch{DepartmentID: &grandchild.ID})
	require.NoError(t, err)
	assignedRows, _ := readDashboard("manager", path+"&department_id="+department.ID)
	require.Len(t, assignedRows, 1)
	require.Equal(t, grandchild.ID, assignedRows["e"].DepartmentID)
	require.Equal(t, EnterpriseCallStats{Calls: 2, Answered: 1, Unanswered: 1, ConnectedSeconds: 120}, assignedRows["e"].EnterpriseCallStats)
	require.EqualValues(t, 2, assignedRows["e"].Tasks)
	require.EqualValues(t, 1, assignedRows["e"].QualityCalls)
	unassigned, _ := readDashboard("manager", path+"&department_id=unassigned")
	require.Len(t, unassigned, 2)
	require.NotContains(t, unassigned, "e")
	get("other-manager", path+"&department_id="+department.ID, http.StatusNotFound)
	var response struct {
		Trend enterpriseDashboardTrend `json:"trend"`
	}
	trendPath := "/api/enterprise/dashboard?from=2026-12-06&to=2026-12-08&direction=outbound"
	require.NoError(t, json.Unmarshal(get("manager", trendPath+"&department_id="+department.ID, http.StatusOK), &response))
	require.Equal(t, EnterpriseAnswerStats{Calls: 1, Answered: 1}, response.Trend.Daily[0].EnterpriseAnswerStats)
	require.NoError(t, json.Unmarshal(get("manager", trendPath, http.StatusOK), &response))
	require.Equal(t, enterpriseDashboardTrend{
		Daily: []enterpriseDashboardDay{
			{Date: "2026-12-06", EnterpriseAnswerStats: EnterpriseAnswerStats{Calls: 2, Answered: 1}},
			{Date: "2026-12-07", EnterpriseAnswerStats: EnterpriseAnswerStats{Calls: 1}},
			{Date: "2026-12-08"},
		},
		Previous: EnterpriseAnswerStats{Calls: 1},
	}, response.Trend)
	other, enabled := readDashboard("other-manager", path)
	require.False(t, enabled)
	require.Len(t, other, 2)
	require.EqualValues(t, 999, other["o"].ConnectedSeconds)
	require.NotContains(t, other, "e")
	invoice := get("manager", "/api/enterprise/billing?month=2026-12&user_id=t", http.StatusOK)
	require.Contains(t, string(invoice), `"usage_cents":75`)
	invoice = get("manager", "/api/enterprise/billing?month=2026-12&user_id=e", http.StatusOK)
	require.Contains(t, string(invoice), `"usage_cents":33`)

	t.Run("connected duration over ten seconds", func(t *testing.T) {
		previous := start.Add(-time.Minute)
		for _, record := range []db.VoiceCallRecord{
			{CallID: "exactly-ten", StartedAt: start, AnsweredAt: &start, DurationSeconds: 10, RecordingName: "short.mp3"},
			{CallID: "eleven", StartedAt: start, AnsweredAt: &start, DurationSeconds: 11},
			{CallID: "previous-ten", StartedAt: previous, AnsweredAt: &previous, DurationSeconds: 10},
			{CallID: "previous-eleven", StartedAt: previous, AnsweredAt: &previous, DurationSeconds: 11},
		} {
			end := record.AnsweredAt.Add(time.Duration(record.DurationSeconds) * time.Second)
			record.DeviceID, record.UserID, record.Direction, record.Status, record.EndedAt = "fixture", "e", "outbound", phone.StatusCompleted, &end
			require.NoError(t, env.db.Create(&record).Error)
		}
		require.NoError(t, env.db.Create(&callquality.Job{CallID: "exactly-ten", EnterpriseID: "one", Status: callquality.Ready}).Error)
		scope := "&department_id=" + department.ID
		allRows, _ := readDashboard("manager", path+scope+"&duration_gt_10=false")
		require.Equal(t, EnterpriseCallStats{Calls: 4, Answered: 3, Unanswered: 1, ConnectedSeconds: 141}, allRows["e"].EnterpriseCallStats)
		require.EqualValues(t, 2, allRows["e"].QualityCalls)

		const filter = "&duration_gt_10=true"
		filteredRows, _ := readDashboard("manager", path+scope+filter)
		require.Equal(t, EnterpriseCallStats{Calls: 2, Answered: 2, ConnectedSeconds: 131}, filteredRows["e"].EnterpriseCallStats)
		require.Equal(t, allRows["e"].EnterpriseTaskStats, filteredRows["e"].EnterpriseTaskStats)
		require.EqualValues(t, 1, filteredRows["e"].QualityCalls)

		var payload struct {
			Trend enterpriseDashboardTrend `json:"trend"`
		}
		require.NoError(t, json.Unmarshal(get("manager", trendPath+scope+filter, http.StatusOK), &payload))
		require.Equal(t, EnterpriseAnswerStats{Calls: 2, Answered: 2}, payload.Trend.Daily[0].EnterpriseAnswerStats)
		require.Equal(t, EnterpriseAnswerStats{Calls: 1, Answered: 1}, payload.Trend.Previous)

		filteredHistory := readHistory(employeeHistoryPath + filter)
		require.Len(t, filteredHistory, 2)
		require.Equal(t, "eleven", filteredHistory[0].CallID)
		require.Equal(t, "answered", filteredHistory[1].CallID)
		require.Empty(t, readHistory(employeeHistoryPath+"&direction=inbound"+filter))
	})
}
