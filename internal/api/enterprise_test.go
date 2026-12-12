package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/billing"
	"github.com/yibaiba/hideck/internal/calltasks"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
)

func taskWorkbook(t *testing.T) []byte {
	t.Helper()
	var output bytes.Buffer
	book := zip.NewWriter(&output)
	for name, content := range map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId2" Target="worksheets/sheet2.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       `<sst><si><t>标识</t></si><si><r><t>手机号</t></r></si><si><t>from-excel</t></si></sst>`,
		"xl/worksheets/sheet2.xml": `<worksheet><sheetData><row><c r="B1" t="s"><v>0</v></c><c r="C1" t="s"><v>1</v></c></row>
		<row><c r="B2" t="s"><v>2</v></c><c r="C2" t="inlineStr"><is><t>01123456789</t></is></c></row></sheetData></worksheet>`,
	} {
		part, err := book.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := book.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestEnterpriseBillingTaskPermissionsAndThirdPartyImports(t *testing.T) {
	test := newResourceAPITest(t)
	ctx := t.Context()
	if err := test.db.AutoMigrate(&calltasks.Item{}, &calltasks.ImportKey{}); err != nil {
		t.Fatal(err)
	}
	var err error
	test.server.billing, err = billing.New(test.db, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	users := map[string]identity.User{}
	for _, group := range []string{"one", "two"} {
		company, err := test.server.identityService.SaveEnterprise(ctx, "", "company-"+group)
		if err != nil {
			t.Fatal(err)
		}
		for _, role := range []identity.EnterpriseRole{identity.EnterpriseAdmin, identity.EnterpriseEmployee} {
			key := group + "-" + string(role)
			user, err := test.server.identityService.CreateUserInEnterprise(ctx, key, "Password9!123456", identity.RoleMember, company.ID, role)
			if err != nil {
				t.Fatal(err)
			}
			users[key] = user
		}
	}
	manager, member, foreign := users["one-admin"], users["one-employee"], users["two-employee"]
	router := gin.New()
	api := router.Group("/api")
	api.POST("/integrations/call-tasks/import", test.server.importIntegrationCallTasks)
	api.Use(func(c *gin.Context) {
		user := users[c.GetHeader("X-Test-Principal")]
		installPrincipal(c, identity.Principal{Role: user.Role, UserID: user.ID, EnterpriseID: user.EnterpriseID, EnterpriseRole: user.EnterpriseRole}, identity.WebSession{})
		c.Next()
	}, test.server.memberRouteGuardMiddleware())
	test.server.registerEnterpriseRoutes(api)
	test.server.registerCallTaskRoutes(api)

	formImport := func(actor, assignee string, status int) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		_ = writer.WriteField("user_id", assignee)
		_ = writer.WriteField("date", "2026-12-01")
		part, err := writer.CreateFormFile("file", "tasks.xlsx")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(taskWorkbook(t))
		_ = writer.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/call-tasks/import", &body)
		req.Header.Set("X-Test-Principal", actor)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("workbook status=%d body=%s", response.Code, response.Body)
		}
	}
	formImport("one-admin", member.ID, 200)
	formImport("one-admin", foreign.ID, 403)
	formImport("one-employee", manager.ID, 403)
	formImport("two-employee", "", 200)
	require := func(actor, method, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		result := resourceRequest(router, actor, method, path, "")
		if result.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, result.Code, result.Body)
		}
		return result
	}
	require("one-admin", http.MethodGet, "/api/call-tasks?user_id="+foreign.ID, 403)
	require("one-employee", http.MethodGet, "/api/enterprise/billing", 403)
	page := require("one-employee", http.MethodGet, "/api/call-tasks?date=2026-12-01&status=pending", 200)
	var data struct {
		Items []calltasks.Item `json:"items"`
	}
	if err := json.Unmarshal(page.Body.Bytes(), &data); err != nil || len(data.Items) != 1 || data.Items[0].Phone != "01123456789" {
		t.Fatalf("Excel row not preserved: %s", page.Body)
	}
	item := data.Items[0]
	if err := calltasks.CheckDial(ctx, test.db, member.ID, item.ID, item.Phone, true); err != nil {
		t.Fatal(err)
	}
	if err := calltasks.CheckDial(ctx, test.db, foreign.ID, item.ID, item.Phone, true); err == nil {
		t.Fatal("foreign task dial allowed")
	}
	if err := db.NewVoiceCallStore(test.db).Upsert(ctx, phone.CallRecord{CallID: "task-call", CallTaskItemID: item.ID, UserID: member.ID, DeviceID: "test", Direction: "outbound", Status: phone.StatusCalling, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	page = require("one-employee", http.MethodGet, "/api/call-tasks?date=2026-12-01&status=called", 200)
	if !strings.Contains(page.Body.String(), `"call_id":"task-call"`) {
		t.Fatal(page.Body.String())
	}
	if !errors.Is(calltasks.CheckDial(ctx, test.db, member.ID, item.ID, item.Phone, true), calltasks.ErrAlreadyDialed) {
		t.Fatal("an attempted item can be dialed again by the sequence")
	}
	notePath := "/api/call-tasks/" + item.ID + "/note"
	for _, attempt := range []struct {
		actor string
		code  int
	}{{"two-employee", 403}, {"one-employee", 200}} {
		res := resourceRequest(router, attempt.actor, http.MethodPatch, notePath, `{"note":"回访时间已确认"}`)
		if res.Code != attempt.code {
			t.Fatalf("note status=%d body=%s", res.Code, res.Body)
		}
	}
	ended := time.Now()
	if err := db.NewVoiceCallStore(test.db).Upsert(ctx, phone.CallRecord{CallID: "task-call", CallTaskItemID: item.ID,
		UserID: member.ID, DeviceID: "test", Direction: "outbound", Status: phone.StatusFailed,
		OutcomeKind: "no_answer", EndedAt: &ended, StartedAt: ended.Add(-30 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	page = require("one-employee", http.MethodGet, "/api/call-tasks?date=2026-12-01&status=called", 200)
	if err := json.Unmarshal(page.Body.Bytes(), &data); err != nil || len(data.Items) != 1 ||
		data.Items[0].Result != "no_answer" || data.Items[0].Note != "回访时间已确认" {
		t.Fatalf("task result or note missing: %s", page.Body)
	}

	keyReply := require("one-admin", http.MethodPost, "/api/call-tasks/import-key?user_id="+member.ID, 201)
	var credential map[string]string
	if err := json.Unmarshal(keyReply.Body.Bytes(), &credential); err != nil {
		t.Fatal(err)
	}
	integrate := func(body string, status int, contains string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/integrations/call-tasks/import", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+credential["key"])
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != status || !strings.Contains(response.Body.String(), contains) {
			t.Fatalf("external result=%d %s", response.Code, response.Body)
		}
	}
	const batch = `{"date":"2026-12-01","items":[{"external_id":"partner","phone":"+12025550123"}]}`
	integrate(batch, 200, `"created":1`)
	integrate(batch, 200, `"existing":1`)
	integrate(`{"date":"2026-12-01","items":[{"external_id":"rollback","phone":"+12025550124"},{"external_id":"partner","phone":"+12025550125"}]}`, 409, "冲突")
	page = require("one-employee", http.MethodGet, "/api/call-tasks?date=2026-12-01", 200)
	if strings.Contains(page.Body.String(), "rollback") {
		t.Fatal("failed batch committed a partial import")
	}
	require("one-admin", http.MethodDelete, "/api/call-tasks/import-key?user_id="+member.ID, 204)
	integrate(batch, 401, "invalid_import_key")

	now := time.Now().UTC()
	started := time.Date(2026, time.December, 1, 2, 3, 4, 0, time.UTC)
	for _, user := range []identity.User{member, foreign} {
		peer := "+12025550126"
		if user.ID == foreign.ID {
			peer = "+12025550127"
		}
		if err := test.db.Create(&billing.CallCharge{RequestID: user.ID, UserID: user.ID, Username: user.Username, Month: "2026-12",
			StartedAt: &started, EndedAt: &now, ChargeCents: 75, ConnectedSeconds: 31, BilledSeconds: 60,
			SourceNumber: "+12025550124", Peer: peer}).Error; err != nil {
			t.Fatal(err)
		}
	}
	invoices := require("one-admin", http.MethodGet, "/api/enterprise/billing?month=2026-12", 200)
	if !strings.Contains(invoices.Body.String(), member.Username) || strings.Contains(invoices.Body.String(), foreign.Username) ||
		!strings.Contains(invoices.Body.String(), `"usage_cents":75`) ||
		!strings.Contains(invoices.Body.String(), `"connected_seconds":31`) || !strings.Contains(invoices.Body.String(), `"billed_seconds":60`) ||
		strings.Contains(invoices.Body.String(), `"call_times"`) {
		t.Fatal(invoices.Body.String())
	}
	details := require("one-admin", http.MethodGet, "/api/enterprise/billing?month=2026-12&include_call_times=1", 200)
	if !strings.Contains(details.Body.String(), `"call_times":[{"started_at":"2026-12-01T02:03:04Z","connected_seconds":31,"source_number":"+12025550124","peer":"+12025550126"}]`) ||
		strings.Contains(details.Body.String(), foreign.Username) || strings.Contains(details.Body.String(), "+12025550127") {
		t.Fatal(details.Body.String())
	}
	page = require("one-admin", http.MethodGet, "/api/enterprise/billing?month=2026-12&user_id="+foreign.ID, 200)
	if !strings.Contains(page.Body.String(), `"invoices":[]`) {
		t.Fatal(page.Body.String())
	}
	enterpriseRole := identity.EnterpriseEmployee
	if _, err := test.server.identityService.UpdateUser(ctx, member.ID, identity.UserPatch{EnterpriseID: &foreign.EnterpriseID, EnterpriseRole: &enterpriseRole}); err != nil {
		t.Fatal(err)
	}
	require("one-admin", http.MethodGet, "/api/call-tasks?user_id="+member.ID, 403)
	page = require("two-admin", http.MethodGet, "/api/call-tasks?date=2026-12-01&user_id="+member.ID, 200)
	if !strings.Contains(page.Body.String(), `"items":[]`) {
		t.Fatal(page.Body.String())
	}
}
