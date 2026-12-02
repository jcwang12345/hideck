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
	body := request("manager", http.MethodPut, "/api/call-quality/rules", `{"name":"Terms","kind":"forbidden","direction":"outbound","phrases":["guaranteed"],"enabled":true}`, 200)
	var saved struct{ Rule callquality.Rule }
	if err := json.Unmarshal([]byte(body), &saved); err != nil {
		t.Fatal(err)
	}
	rule := saved.Rule
	if rule.ID == "" || rule.Version != 1 {
		t.Fatalf("invalid rule: %+v", rule)
	}
	rule.Enabled = false
	payload, _ := json.Marshal(rule)
	request("manager", http.MethodPut, "/api/call-quality/rules", string(payload), 200)
	request("manager", http.MethodPut, "/api/call-quality/rules", string(payload), 409)
	request("outsider", http.MethodPut, "/api/call-quality/rules", string(payload), 404)
	findings, _ := callquality.JSON([]callquality.Finding{{RuleID: rule.ID, Result: "suspected", SegmentIDs: []int{1}}})
	if err := database.Model(&callquality.Job{}).Where("call_id = ?", call.CallID).Updates(map[string]any{"status": "ready", "findings": findings}).Error; err != nil {
		t.Fatal(err)
	}
	path := "/api/call-quality/calls/sample"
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
}
