package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
)

func TestCallQualityEnterpriseScopePlaybackAndReview(t *testing.T) {
	env := newResourceAPITest(t)
	database := env.db
	if err := database.AutoMigrate(&callquality.Job{}, &callquality.Rule{}, &callquality.Review{}, &callquality.EnterpriseAccess{}); err != nil {
		t.Fatal(err)
	}
	env.server.callQuality = &callquality.Worker{DB: database}
	env.server.SetVoiceRecordingDirectory(t.TempDir())
	users := map[string]identity.Principal{
		"admin":    {UserID: "admin-id", Role: identity.RoleAdmin},
		"manager":  {UserID: "manager-id", Role: identity.RoleMember, EnterpriseID: "enterprise-one", EnterpriseRole: identity.EnterpriseAdmin},
		"outsider": {UserID: "other-id", Role: identity.RoleMember, EnterpriseID: "enterprise-two", EnterpriseRole: identity.EnterpriseAdmin},
		"employee": {UserID: "employee-id", Role: identity.RoleMember, EnterpriseID: "enterprise-one", EnterpriseRole: identity.EnterpriseEmployee},
	}
	for _, account := range []identity.User{
		{ID: "employee-id", Username: "employee-one", UsernameNormalized: "employee-one", Role: identity.RoleMember, EnterpriseID: "enterprise-one"},
		{ID: "other-id", Username: "employee-two", UsernameNormalized: "employee-two", Role: identity.RoleMember, EnterpriseID: "enterprise-two"},
		{ID: "personal-id", Username: "personal-user", UsernameNormalized: "personal-user", Role: identity.RoleMember},
	} {
		if err := database.Create(&account).Error; err != nil {
			t.Fatal(err)
		}
	}
	router := gin.New()
	api := router.Group("/api", func(c *gin.Context) {
		installPrincipal(c, users[c.GetHeader("X-Test-Principal")], identity.WebSession{})
	}, env.server.memberRouteGuardMiddleware())
	env.server.registerCallQualityRoutes(api)
	request := func(user, method, path, body string, status int) string {
		t.Helper()
		response := resourceRequest(router, user, method, path, body)
		if response.Code != status {
			t.Fatalf("%s %s %s returned %d: %s", user, method, path, response.Code, response.Body)
		}
		return response.Body.String()
	}
	request("manager", http.MethodGet, "/api/call-quality/calls", "", 403)
	for _, id := range []string{"enterprise-one", "enterprise-two"} {
		if err := database.Create(&callquality.EnterpriseAccess{EnterpriseID: id, Enabled: true}).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	call := phone.CallRecord{CallID: "sample", UserID: "employee-id", DeviceID: "test", Direction: "outbound", Status: "ended",
		StartedAt: now.Add(-15 * time.Second), AnsweredAt: &now, EndedAt: &now, RecordingName: "call_test_quality.mp3", QualityScope: "enterprise-one", QualityMode: "both"}
	store := db.NewVoiceCallStore(database)
	if err := store.Upsert(t.Context(), call); err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(t.Context(), call); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.server.voiceRecordingDirectory, call.RecordingName), []byte("test-audio"), 0600); err != nil {
		t.Fatal(err)
	}
	path := "/api/call-quality/calls/sample"
	for _, endpoint := range []string{"/api/call-quality/calls", path} {
		if value := request("manager", http.MethodGet, endpoint, "", 200); !strings.Contains(value, `"state":"waiting_terminal"`) {
			t.Fatalf("expected waiting terminal, got %s", value)
		}
	}
	if err := database.Model(&callquality.Job{}).Where("call_id = ?", call.CallID).
		Updates(map[string]any{"failure": "测试录音下载失败", "next_run": now.Add(time.Minute)}).Error; err != nil {
		t.Fatal(err)
	}
	if value := request("manager", http.MethodGet, path, "", 200); !strings.Contains(value, `"state":"retry"`) ||
		!strings.Contains(value, `"next_at"`) {
		t.Fatalf("expected retry time and status, got %s", value)
	}
	request("manager", http.MethodPut, "/api/call-quality/rules", `{"name":"Terms","kind":"forbidden","direction":"outbound","phrases":["guaranteed"],"enabled":true}`, 400)
	request("manager", http.MethodPut, "/api/call-quality/rules", `{"name":"Terms","kind":"forbidden","direction":"outbound","phrases":["guaranteed"],"user_ids":["other-id"],"enabled":true}`, 400)
	body := request("manager", http.MethodPut, "/api/call-quality/rules", `{"name":"Terms","kind":"forbidden","direction":"outbound","phrases":["guaranteed"],"user_ids":["employee-id"],"enabled":true}`, 200)
	var saved struct{ Rule callquality.Rule }
	if err := json.Unmarshal([]byte(body), &saved); err != nil {
		t.Fatal(err)
	}
	rule := saved.Rule
	if rule.ID == "" || rule.Version != 1 || len(rule.UserIDs) != 1 || rule.UserIDs[0] != "employee-id" {
		t.Fatalf("invalid rule: %+v", rule)
	}
	eligible := request("manager", http.MethodGet, "/api/call-quality/rules", "", 200)
	if !strings.Contains(eligible, "employee-one") || strings.Contains(eligible, "employee-two") {
		t.Fatalf("unexpected employee choices: %s", eligible)
	}
	assertRules := func(scope, user string, count int) {
		t.Helper()
		rules, err := callquality.RulesForCall(database, scope, user)
		if err != nil || len(rules) != count {
			t.Fatalf("scope %s user %s has %d rules, want %d: %v", scope, user, len(rules), count, err)
		}
	}
	assertRules("enterprise-one", "employee-id", 1)
	assertRules("enterprise-one", "other-id", 0)
	rule.Enabled = false
	payload, _ := json.Marshal(rule)
	request("manager", http.MethodPut, "/api/call-quality/rules", string(payload), 200)
	request("manager", http.MethodPut, "/api/call-quality/rules", string(payload), 409)
	request("outsider", http.MethodPut, "/api/call-quality/rules", string(payload), 404)
	findings, _ := callquality.JSON([]callquality.Finding{{RuleID: rule.ID, Result: "suspected", SegmentIDs: []int{1}}})
	if err := database.Model(&callquality.Job{}).Where("call_id = ?", call.CallID).Updates(map[string]any{"status": "ready", "findings": findings}).Error; err != nil {
		t.Fatal(err)
	}
	request("outsider", http.MethodGet, path, "", 404)
	request("employee", http.MethodGet, path+"/audio", "", 403)
	request("admin", http.MethodGet, path, "", 404)
	if value := request("manager", http.MethodGet, path+"/audio", "", 200); value != "test-audio" {
		t.Fatal("wrong recording")
	}
	if value := request("manager", http.MethodGet, "/api/call-quality/calls?review=pending", "", 200); !strings.Contains(value, `"needs_review":1`) {
		t.Fatalf("expected pending call, got %s", value)
	}
	request("manager", http.MethodPost, path+"/reviews", `{"rule_id":"`+rule.ID+`","decision":"confirmed","note":"Verified"}`, 201)
	if value := request("manager", http.MethodGet, path, "", 200); !strings.Contains(value, `"decision":"confirmed"`) {
		t.Fatalf("missing saved review in %s", value)
	}
	if value := request("manager", http.MethodGet, "/api/call-quality/calls?review=pending", "", 200); !strings.Contains(value, `"total":0`) {
		t.Fatalf("review still pending in %s", value)
	}
	request("manager", http.MethodPost, path+"/reviews", `{"rule_id":"`+rule.ID+`","decision":"needs_review"}`, 201)
	if value := request("manager", http.MethodGet, "/api/call-quality/calls?review=pending", "", 200); !strings.Contains(value, `"total":1`) {
		t.Fatalf("call should be pending again in %s", value)
	}
	request("admin", http.MethodPut, "/api/call-quality/rules", `{"name":"Required greeting","kind":"required","direction":"outbound","phrases":["hello"],"user_ids":["employee-id","personal-id"],"enabled":true}`, 200)
	if scope, capture := callquality.AuthorizedCapture(database, t.Context(), "personal-id"); !capture || scope != "user:personal-id" {
		t.Fatalf("standalone assigned user must receive dual-channel capture, got %s %t", scope, capture)
	}
	assertRules("enterprise-one", "employee-id", 1)
	assertRules("user:personal-id", "personal-id", 1)
	assertRules("enterprise-two", "other-id", 0)
	request("admin", http.MethodGet, path, "", 200)
	request("manager", http.MethodPatch, path+"/roles", `{"transcript_revision":0,"roles":{"1":"agent"}}`, 400)
	segments, _ := callquality.JSON([]callquality.Segment{
		{ID: 1, Role: "unknown", Text: "Hello", EndMS: 900},
		{ID: 2, Role: "unknown", Text: "Hi", StartMS: 920, EndMS: 1300},
	})
	if err := database.Model(&callquality.Job{}).Where("call_id = ?", call.CallID).
		Updates(map[string]any{"audio_mode": "mixed", "segments": segments}).Error; err != nil {
		t.Fatal(err)
	}
	request("outsider", http.MethodPatch, path+"/roles", `{"transcript_revision":0,"roles":{"1":"agent"}}`, 404)
	request("manager", http.MethodPatch, path+"/roles", `{"transcript_revision":0,"roles":{"99":"agent"}}`, 400)
	request("manager", http.MethodPatch, path+"/roles", `{"transcript_revision":0,"roles":{"1":"agent"}}`, 204)
	request("manager", http.MethodPatch, path+"/roles", `{"transcript_revision":0,"roles":{"2":"remote"}}`, 409)
	if detail := request("manager", http.MethodGet, path, "", 200); !strings.Contains(detail, `"agent_roles_ready":false`) {
		t.Fatalf("partially labeled transcript must not be sent for AI: %s", detail)
	}
	request("manager", http.MethodPatch, path+"/roles", `{"transcript_revision":1,"roles":{"2":"remote"}}`, 204)
	detail := request("manager", http.MethodGet, path, "", 200)
	for _, expected := range []string{`"agent_roles_ready":true`, `"transcript_revision":2`, `"role":"agent"`, `"role":"remote"`, `"reviews":[]`} {
		if !strings.Contains(detail, expected) {
			t.Fatalf("expected %s in fully labeled call: %s", expected, detail)
		}
	}
	token := filepath.Join(t.TempDir(), "test-token")
	if err := os.WriteFile(token, []byte("local-test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SKY_CARD_SKYAPI_TOKEN_FILE", token)
	env.server.callQuality.DeepSeek = callquality.LocalDeepSeek()
	request("admin", http.MethodPost, path+"/semantic", `{"confirmed":true,"transcript_revision":1,"rows":{"1":"Hello"}}`, 409)
	request("admin", http.MethodPost, path+"/semantic", `{"confirmed":true,"transcript_revision":2,"rows":{"1":"Hello","2":"Hi"}}`, 400)
	request("admin", http.MethodPost, path+"/semantic", `{"confirmed":true,"transcript_revision":2,"rows":{"1":"Hello"}}`, 202)
}
