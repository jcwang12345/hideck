package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type resourceAPITest struct {
	server *Server
	router http.Handler
	db     *gorm.DB
	admin  identity.User
	member identity.User
}

func newResourceAPITest(t *testing.T) resourceAPITest {
	t.Helper()
	gin.SetMode(gin.TestMode)
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "api-resources.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := identity.Migrate(database); err != nil {
		t.Fatal(err)
	}
	if err := database.AutoMigrate(
		&resourcecatalog.CardContainer{}, &resourcecatalog.SubscriptionProfile{},
		&resourcecatalog.PhoneNumber{}, &resourcecatalog.PhoneNumberExclusion{}, &resourcecatalog.NumberPool{},
		&resourcecatalog.NumberPoolMember{}, &resourcecatalog.NumberPoolUser{},
		&resourcecatalog.DispatchPolicy{}, &resourcecatalog.AuditEvent{},
		&db.VoiceCallRecord{}, &db.SIMSubscription{}, &db.PendingPhoneNumber{},
	); err != nil {
		t.Fatal(err)
	}
	if err := dispatch.Migrate(database); err != nil {
		t.Fatal(err)
	}
	identityService := identity.NewServiceWithOptions(database, identity.Options{BcryptCost: bcrypt.MinCost})
	admin, _, err := identityService.EnsureBootstrapAdmin(t.Context(), "admin", "CorrectHorse9!")
	if err != nil {
		t.Fatal(err)
	}
	member, err := identityService.CreateUser(t.Context(), "member", "MemberPassword9!", identity.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := dispatch.New(database, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{
		identityService: identityService,
		resourceCatalog: resourcecatalog.NewService(database),
		dispatcher:      dispatcher,
	}
	oldDatabase := db.DB
	db.DB = database
	t.Cleanup(func() { db.DB = oldDatabase })

	router := gin.New()
	api := router.Group("/api")
	api.Use(func(c *gin.Context) {
		var user identity.User
		switch c.GetHeader("X-Test-Principal") {
		case "admin":
			user = admin
		case "member":
			user = member
		default:
			c.Next()
			return
		}
		installPrincipal(c, identity.Principal{
			UserID: user.ID, Username: user.Username, Role: user.Role, SessionVersion: user.SessionVersion,
		}, identity.WebSession{})
		c.Next()
	})
	// Keep the existing card-policy wildcard mounted to catch Gin route-tree
	// conflicts when resource routes are registered in the production group.
	api.GET("/cards/:iccid/policy", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	server.registerResourceRoutes(api)
	server.registerIdentityAdminRoutes(api.Group("/admin", RequireRole(identity.RoleAdmin)))
	return resourceAPITest{server: server, router: router, db: database, admin: admin, member: member}
}

func TestResourceDeletionProtectsReferencesAndPreservesHistory(t *testing.T) {
	test := newResourceAPITest(t)
	ctx := t.Context()
	catalog := test.server.resourceCatalog
	pool, err := catalog.CreateNumberPool(ctx, test.admin.ID, resourcecatalog.CreateNumberPoolInput{Name: "QA delete pool"})
	if err != nil {
		t.Fatal(err)
	}
	number, err := catalog.UpsertPhoneNumber(ctx, test.admin.ID, resourcecatalog.PhoneNumberInput{E164: "+12025550142"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.ReplacePoolMembers(ctx, test.admin.ID, pool.ID, []resourcecatalog.PoolMemberInput{{PhoneNumberID: number.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.ReplacePoolUsers(ctx, test.admin.ID, pool.ID, []resourcecatalog.PoolUserInput{{UserID: test.member.ID}}); err != nil {
		t.Fatal(err)
	}
	policy, err := catalog.UpsertDispatchPolicy(ctx, test.admin.ID, resourcecatalog.DispatchPolicyInput{
		NumberPoolID: pool.ID, Name: "QA delete policy",
	})
	if err != nil {
		t.Fatal(err)
	}
	deleteRequest := func(role, path string, status int) {
		t.Helper()
		response := resourceRequest(test.router, role, http.MethodDelete, "/api"+path, "")
		if response.Code != status {
			t.Fatalf("DELETE %s as %s: got %d, want %d, body=%s", path, role, response.Code, status, response.Body.String())
		}
	}
	poolPath := "/number-pools/" + pool.ID
	numberPath := "/phone-numbers/" + number.ID
	policyPath := "/dispatch-policies/" + policy.ID
	memberPath := "/admin/users/" + test.member.ID + "/account"
	for _, path := range []string{poolPath, numberPath, policyPath, memberPath} {
		deleteRequest("member", path, http.StatusForbidden)
	}
	deleteRequest("admin", "/admin/users/"+test.admin.ID+"/account", http.StatusConflict)
	deleteRequest("admin", numberPath, http.StatusConflict)
	deleteRequest("admin", poolPath, http.StatusConflict)

	if err := test.db.AutoMigrate(&db.AutomaticTaskRecord{}); err != nil {
		t.Fatal(err)
	}
	task := db.AutomaticTaskRecord{Enabled: true, Trigger: "remote_decline_threshold", TriggerPoolID: pool.ID}
	if err := test.db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	deleteRequest("admin", policyPath, http.StatusConflict)
	if err := test.db.Model(&task).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	deleteRequest("admin", policyPath, http.StatusNoContent)
	deleteRequest("admin", poolPath, http.StatusConflict)
	if err := test.db.Delete(&task).Error; err != nil {
		t.Fatal(err)
	}

	reservation, err := test.server.dispatcher.Reserve(ctx, dispatch.ReserveInput{
		PoolID: pool.ID, Callee: "+12025550148", UserID: test.member.ID,
	}, []dispatch.Candidate{{
		PoolID: pool.ID, CardID: "card", ProfileID: "profile", DeviceID: "wwan0", NumberID: number.ID,
		Online: true, Enabled: true, IMSReady: true, AlreadyActive: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	deleteRequest("admin", poolPath, http.StatusConflict)
	deleteRequest("admin", memberPath, http.StatusConflict)
	if _, err := catalog.ReplacePoolMembers(ctx, test.admin.ID, pool.ID, nil); err != nil {
		t.Fatal(err)
	}
	deleteRequest("admin", numberPath, http.StatusConflict)
	if err := test.server.dispatcher.Release(ctx, reservation.Lease.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	deleteRequest("admin", memberPath, http.StatusNoContent)
	deleteRequest("admin", memberPath, http.StatusNotFound)
	var grants int64
	if err := test.db.Model(&resourcecatalog.NumberPoolUser{}).Where("user_id = ?", test.member.ID).Count(&grants).Error; err != nil || grants != 0 {
		t.Fatalf("deleted user's grants: %d, %v", grants, err)
	}
	if _, err := catalog.ReplacePoolMembers(ctx, test.admin.ID, pool.ID, []resourcecatalog.PoolMemberInput{{PhoneNumberID: number.ID}}); err != nil {
		t.Fatal(err)
	}
	deleteRequest("admin", poolPath, http.StatusNoContent)
	if _, err := catalog.GetPhoneNumber(ctx, number.ID); err != nil {
		t.Fatalf("pool deletion removed the number: %v", err)
	}
	deleteRequest("admin", numberPath, http.StatusNoContent)
	deleteRequest("admin", numberPath, http.StatusNotFound)
	if err := test.db.First(&dispatch.CallRequest{}, "id = ?", reservation.Request.ID).Error; err != nil {
		t.Fatalf("deletion removed call history: %v", err)
	}
	var audits int64
	if err := test.db.Model(&resourcecatalog.AuditEvent{}).Where("action IN ?", []string{
		"number_pool.deleted", "phone_number.deleted", "dispatch_policy.deleted", "user.deleted",
	}).Count(&audits).Error; err != nil || audits != 4 {
		t.Fatalf("deletion audit count=%d, error=%v", audits, err)
	}
}

func resourceRequest(router http.Handler, principal, method, path, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("X-Test-Principal", principal)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestResourceRoutesEnforceRBACAndNumberPoolScope(t *testing.T) {
	test := newResourceAPITest(t)
	ctx := t.Context()
	first, err := test.server.resourceCatalog.CreateNumberPool(ctx, test.admin.ID, resourcecatalog.CreateNumberPoolInput{Name: "member pool"})
	if err != nil {
		t.Fatal(err)
	}
	privatePool, err := test.server.resourceCatalog.CreateNumberPool(ctx, test.admin.ID, resourcecatalog.CreateNumberPoolInput{Name: "admin only"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := test.server.resourceCatalog.ReplacePoolUsers(ctx, test.admin.ID, first.ID, []resourcecatalog.PoolUserInput{{UserID: test.member.ID}}); err != nil {
		t.Fatal(err)
	}
	unknown, err := test.server.resourceCatalog.SyncObservation(ctx, resourcecatalog.CardObservation{
		StableContainerKey: "cached-reader/slot-1", CardPresent: true, ProfilesComplete: true,
		Profiles: []resourcecatalog.ProfileObservation{{ICCID: "8901000000000000001", Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Type != resourcecatalog.CardContainerTypeUnknown {
		t.Fatalf("card type=%s, want unknown", unknown.Type)
	}

	if response := resourceRequest(test.router, "member", http.MethodGet, "/api/cards", ""); response.Code != http.StatusForbidden {
		t.Fatalf("member cards status=%d body=%s", response.Code, response.Body.String())
	}
	if response := resourceRequest(test.router, "member", http.MethodPost, "/api/number-pools", `{"name":"forbidden"}`); response.Code != http.StatusForbidden {
		t.Fatalf("member pool create status=%d body=%s", response.Code, response.Body.String())
	}
	memberList := resourceRequest(test.router, "member", http.MethodGet, "/api/number-pools", "")
	if memberList.Code != http.StatusOK {
		t.Fatalf("member list status=%d body=%s", memberList.Code, memberList.Body.String())
	}
	var memberPayload struct {
		Pools []resourcecatalog.NumberPool `json:"number_pools"`
	}
	if err := json.Unmarshal(memberList.Body.Bytes(), &memberPayload); err != nil {
		t.Fatal(err)
	}
	if len(memberPayload.Pools) != 1 || memberPayload.Pools[0].ID != first.ID {
		t.Fatalf("member pools=%+v", memberPayload.Pools)
	}
	adminList := resourceRequest(test.router, "admin", http.MethodGet, "/api/number-pools", "")
	var adminPayload struct {
		Pools []resourcecatalog.NumberPool `json:"number_pools"`
	}
	if err := json.Unmarshal(adminList.Body.Bytes(), &adminPayload); err != nil {
		t.Fatal(err)
	}
	if len(adminPayload.Pools) != 2 {
		t.Fatalf("admin pools=%+v", adminPayload.Pools)
	}
	if adminPayload.Pools[0].ID != privatePool.ID && adminPayload.Pools[1].ID != privatePool.ID {
		t.Fatalf("admin cannot see the private pool: %+v", adminPayload.Pools)
	}
	cards := resourceRequest(test.router, "admin", http.MethodGet, "/api/cards", "")
	if cards.Code != http.StatusOK || !strings.Contains(cards.Body.String(), `"card_type":"unknown"`) {
		t.Fatalf("cards status=%d body=%s", cards.Code, cards.Body.String())
	}
}

func TestResourceManagementEndpointsRejectMembersAndAnonymousUsers(t *testing.T) {
	test := newResourceAPITest(t)
	for _, request := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/cards", ""},
		{http.MethodPost, "/api/cards/card-1/disable", `{}`},
		{http.MethodPost, "/api/cards/card-1/enable", ""},
		{http.MethodPost, "/api/cards/card-1/profiles/profile-1/actions/activate", ""},
		{http.MethodPost, "/api/number-pools", `{"name":"pool"}`},
		{http.MethodPatch, "/api/number-pools/pool-1", `{"enabled":false}`},
		{http.MethodPut, "/api/number-pools/pool-1/members", `{"members":[]}`},
		{http.MethodPut, "/api/number-pools/pool-1/users", `{"users":[]}`},
		{http.MethodGet, "/api/phone-numbers", ""},
		{http.MethodPost, "/api/phone-numbers", `{"e164":"+12025550100"}`},
		{http.MethodGet, "/api/dispatch-policies", ""},
		{http.MethodPost, "/api/dispatch-policies", `{}`},
		{http.MethodGet, "/api/audit-events", ""},
	} {
		response := resourceRequest(test.router, "member", request.method, request.path, request.body)
		if response.Code != http.StatusForbidden {
			t.Errorf("member %s %s status=%d body=%s", request.method, request.path, response.Code, response.Body.String())
		}
	}
	for _, path := range []string{"/api/number-pools", "/api/call-records"} {
		response := resourceRequest(test.router, "", http.MethodGet, path, "")
		if response.Code != http.StatusUnauthorized {
			t.Errorf("anonymous GET %s status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
}

func TestManualProfileActivationValidatesCardAndProfileBeforeDeviceMutation(t *testing.T) {
	test := newResourceAPITest(t)
	test.server.pool = device.NewPool(&config.Config{})
	physical, err := test.server.resourceCatalog.SyncObservation(t.Context(), resourcecatalog.CardObservation{
		StableContainerKey: "reader/physical", DeviceID: "dev-physical", CardPresent: true,
		PhysicalUICCConfirmed: true, ProfilesComplete: true,
		Profiles: []resourcecatalog.ProfileObservation{{ICCID: "8901000000000000081", Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	physicalResponse := resourceRequest(test.router, "admin", http.MethodPost,
		"/api/cards/"+physical.ID+"/profiles/"+physical.Profiles[0].ID+"/actions/activate", "")
	if physicalResponse.Code != http.StatusConflict || !strings.Contains(physicalResponse.Body.String(), `"code":"unsupported_card"`) {
		t.Fatalf("physical switch status=%d body=%s", physicalResponse.Code, physicalResponse.Body.String())
	}

	euicc, err := test.server.resourceCatalog.SyncObservation(t.Context(), resourcecatalog.CardObservation{
		StableContainerKey: "reader/euicc", DeviceID: "dev-euicc", CardPresent: true,
		EID: "89049032000001000000113509931081", ProfilesComplete: true,
		Profiles: []resourcecatalog.ProfileObservation{{ICCID: "8901000000000000082", Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	missing := resourceRequest(test.router, "admin", http.MethodPost,
		"/api/cards/"+euicc.ID+"/profiles/missing/actions/activate", "")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"profile_not_found"`) {
		t.Fatalf("missing profile status=%d body=%s", missing.Code, missing.Body.String())
	}
	offline := resourceRequest(test.router, "admin", http.MethodPost,
		"/api/cards/"+euicc.ID+"/profiles/"+euicc.Profiles[0].ID+"/actions/activate", "")
	if offline.Code != http.StatusConflict || !strings.Contains(offline.Body.String(), `"code":"device_offline"`) {
		t.Fatalf("offline switch status=%d body=%s", offline.Code, offline.Body.String())
	}
}

func TestCardDailyDisableEnableAndStatsMapping(t *testing.T) {
	test := newResourceAPITest(t)
	card, err := test.server.resourceCatalog.SyncObservation(t.Context(), resourcecatalog.CardObservation{
		StableContainerKey: "cached-reader/slot-1", CardPresent: true, ProfilesComplete: true,
		Profiles: []resourcecatalog.ProfileObservation{{ICCID: "8901000000000000002", Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}

	missing := resourceRequest(test.router, "admin", http.MethodPost, "/api/cards/missing/disable", `{}`)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing card status=%d body=%s", missing.Code, missing.Body.String())
	}
	disable := resourceRequest(test.router, "admin", http.MethodPost, "/api/cards/"+card.ID+"/disable", `{"reason":"manual review"}`)
	if disable.Code != http.StatusOK || !strings.Contains(disable.Body.String(), `"disabled_reason":"manual review"`) {
		t.Fatalf("disable status=%d body=%s", disable.Code, disable.Body.String())
	}
	if err := test.db.Model(&dispatch.CardDailyStat{}).
		Where("card_id = ?", card.ID).
		Updates(map[string]any{"call_count": 4, "remote_decline_count": 2}).Error; err != nil {
		t.Fatal(err)
	}
	cards := resourceRequest(test.router, "admin", http.MethodGet, "/api/cards", "")
	for _, fragment := range []string{`"status":"disabled"`, `"daily_calls":4`, `"daily_rejections":2`, `"disabled_reason":"manual review"`} {
		if !strings.Contains(cards.Body.String(), fragment) {
			t.Fatalf("cards missing %s: status=%d body=%s", fragment, cards.Code, cards.Body.String())
		}
	}

	enable := resourceRequest(test.router, "admin", http.MethodPost, "/api/cards/"+card.ID+"/enable", "")
	if enable.Code != http.StatusOK {
		t.Fatalf("enable status=%d body=%s", enable.Code, enable.Body.String())
	}
	disabled, stat, err := test.server.dispatcher.CardDisabledToday(t.Context(), card.ID)
	if err != nil || disabled || stat.CallCount != 4 || stat.RemoteDeclineCount != 2 {
		t.Fatalf("enabled stat=%+v disabled=%v err=%v", stat, disabled, err)
	}
	audit := resourceRequest(test.router, "admin", http.MethodGet, "/api/audit-events?limit=20", "")
	if !strings.Contains(audit.Body.String(), "card.manually_disabled") || !strings.Contains(audit.Body.String(), "card.manually_enabled") {
		t.Fatalf("audit status=%d body=%s", audit.Code, audit.Body.String())
	}
}

func TestNumberInventoryUsesCurrentSIMInsteadOfHistoricalVerification(t *testing.T) {
	fixture := newResourceAPITest(t)
	ctx := t.Context()
	catalog := fixture.server.resourceCatalog
	pool := device.NewPool(&config.Config{})
	fixture.server.pool = pool
	t.Cleanup(func() { _ = pool.Shutdown() })

	const liveICCID, oldICCID, offlineICCID = "8901000000000000001", "8901000000000000002", "8901000000000000003"
	pool.AttachWorkerWithSMSIdentityForTest(&device.Worker{
		ID: "inventory-dev", Config: config.DeviceConfig{Name: "语音设备"},
	}, device.SMSIdentity{ICCID: liveICCID})
	card, err := catalog.SyncObservation(ctx, resourcecatalog.CardObservation{
		StableContainerKey: "inventory-dev/primary", DeviceID: "inventory-dev",
		CardPresent: true, PhysicalUICCConfirmed: true, ProfilesComplete: true,
		// Deliberately keep the stale Profile marked active in the catalog.
		Profiles: []resourcecatalog.ProfileObservation{{ICCID: oldICCID, Active: true}, {ICCID: liveICCID}},
	})
	if err != nil {
		t.Fatal(err)
	}
	offlineCard, err := catalog.SyncObservation(ctx, resourcecatalog.CardObservation{
		StableContainerKey: "offline-inventory/primary", DeviceID: "offline-inventory",
		CardPresent: true, ProfilesComplete: true,
		Profiles: []resourcecatalog.ProfileObservation{{ICCID: offlineICCID, Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	numbers := map[string]string{liveICCID: "+12025550131", oldICCID: "+12025550132", offlineICCID: "+12025550133"}
	for _, profile := range append(card.Profiles, offlineCard.Profiles...) {
		e164 := numbers[profile.ICCID]
		if err := fixture.db.Create(&db.PendingPhoneNumber{ICCID: profile.ICCID, PhoneNumber: e164}).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.UpsertPhoneNumber(ctx, fixture.admin.ID, resourcecatalog.PhoneNumberInput{
			SubscriptionProfileID: profile.ID, E164: e164, Status: "available",
		}); err != nil {
			t.Fatal(err)
		}
	}
	res := resourceRequest(fixture.router, "admin", http.MethodGet, "/api/phone-numbers", "")
	var result struct {
		PhoneNumbers []struct {
			E164           string
			Status         string
			DeviceVerified bool   `json:"device_verified"`
			DeviceStatus   string `json:"device_status"`
			DeviceID       string `json:"device_id"`
			DeviceName     string `json:"device_name"`
		} `json:"phone_numbers"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || res.Code != http.StatusOK || len(result.PhoneNumbers) != len(numbers) {
		t.Fatalf("phone number list: %d %s (%v)", res.Code, res.Body.String(), err)
	}
	want := map[string]struct{ status, id, name string }{
		numbers[liveICCID]:    {"current", "inventory-dev", "语音设备"},
		numbers[oldICCID]:     {"not_present", "inventory-dev", "语音设备"},
		numbers[offlineICCID]: {"offline", "offline-inventory", ""},
	}
	for _, row := range result.PhoneNumbers {
		expected := want[row.E164]
		if row.Status != "available" || !row.DeviceVerified || row.DeviceStatus != expected.status ||
			row.DeviceID != expected.id || row.DeviceName != expected.name {
			t.Errorf("phone number list row: %+v, wanted device %+v", row, expected)
		}
	}
	const newNumber = "+12025550134"
	if err := fixture.db.Model(&db.PendingPhoneNumber{}).
		Where("iccid = ?", liveICCID).Update("phone_number", newNumber).Error; err != nil {
		t.Fatal(err)
	}
	res = resourceRequest(fixture.router, "admin", http.MethodGet, "/api/phone-numbers", "")
	if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || res.Code != http.StatusOK || len(result.PhoneNumbers) != len(numbers)+1 {
		t.Fatalf("automatically refreshed inventory: %d %s (%v)", res.Code, res.Body.String(), err)
	}
	var current, changed bool
	for _, row := range result.PhoneNumbers {
		switch row.E164 {
		case newNumber:
			current = row.DeviceVerified && row.DeviceStatus == "current" && row.DeviceID == "inventory-dev"
		case numbers[liveICCID]:
			changed = !row.DeviceVerified && row.DeviceStatus == "number_changed"
		}
	}
	if !current || !changed {
		t.Fatalf("did not identify the new and superseded numbers: %+v", result.PhoneNumbers)
	}
}

func TestPhoneNumberCallingCodeSettings(t *testing.T) {
	test := newResourceAPITest(t)
	ctx := t.Context()
	card, err := test.server.resourceCatalog.SyncObservation(ctx, resourcecatalog.CardObservation{
		StableContainerKey: "calling-code-test", DeviceID: "wwan0", CardPresent: true, ProfilesComplete: true,
		Profiles: []resourcecatalog.ProfileObservation{{ICCID: "8901001", IMSI: "310260000000001", Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := test.db.Create(&db.SIMSubscription{IMSI: "310260000000001", CurrentICCID: "8901001", PhoneNumber: "+12025550100"}).Error; err != nil {
		t.Fatal(err)
	}
	profileBody := `"subscription_profile_id":"` + card.Profiles[0].ID + `"`
	create := resourceRequest(test.router, "admin", http.MethodPost, "/api/phone-numbers", `{`+profileBody+`,"allowed_calling_codes":[" +44 ","+1","+1"]}`)
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", create.Code, create.Body.String())
	}
	var payload struct {
		Number resourcecatalog.PhoneNumber `json:"phone_number"`
	}
	if err := json.Unmarshal(create.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	idBody := `"id":"` + payload.Number.ID + `"`
	for _, tt := range []struct {
		name, principal, body, codes string
		status                       int
	}{
		{"member denied", "member", idBody + `,"allowed_calling_codes":[]`, "+1,+44", http.StatusForbidden},
		{"unassigned calling code", "admin", idBody + `,"allowed_calling_codes":["+999"]`, "+1,+44", http.StatusBadRequest},
		{"omitted in update", "admin", idBody + `,"label":"test"`, "+1,+44", http.StatusOK},
		{"omitted in reimport", "admin", profileBody, "+1,+44", http.StatusCreated},
		{"explicit update", "admin", idBody + `,"allowed_calling_codes":["+852"]`, "+852", http.StatusOK},
		{"clear on reimport", "admin", profileBody + `,"allowed_calling_codes":[]`, "", http.StatusCreated},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := resourceRequest(test.router, tt.principal, http.MethodPost, "/api/phone-numbers", `{`+tt.body+`}`)
			if response.Code != tt.status {
				t.Fatalf("status = %d, want %d, body = %s", response.Code, tt.status, response.Body.String())
			}
			stored, err := test.server.resourceCatalog.GetPhoneNumber(ctx, payload.Number.ID)
			if got := strings.Join(stored.AllowedCallingCodes, ","); err != nil || got != tt.codes {
				t.Fatalf("stored calling codes = %q, err = %v, want %q", got, err, tt.codes)
			}
		})
	}
}

func TestResourceMutationValidationAndAudit(t *testing.T) {
	test := newResourceAPITest(t)

	unknownField := resourceRequest(test.router, "admin", http.MethodPost, "/api/number-pools", `{"name":"pool","unexpected":true}`)
	if unknownField.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status=%d body=%s", unknownField.Code, unknownField.Body.String())
	}
	create := resourceRequest(test.router, "admin", http.MethodPost, "/api/number-pools", `{"name":"pool"}`)
	if create.Code != http.StatusCreated {
		t.Fatalf("create pool status=%d body=%s", create.Code, create.Body.String())
	}
	var created struct {
		Pool resourcecatalog.NumberPool `json:"number_pool"`
	}
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if response := resourceRequest(test.router, "admin", http.MethodPatch, "/api/number-pools/"+created.Pool.ID, `{}`); response.Code != http.StatusBadRequest {
		t.Fatalf("empty patch status=%d body=%s", response.Code, response.Body.String())
	}

	invalidNumber := resourceRequest(test.router, "admin", http.MethodPost, "/api/phone-numbers", `{"e164":"+12025550100"}`)
	if invalidNumber.Code != http.StatusBadRequest {
		t.Fatalf("invalid number status=%d body=%s", invalidNumber.Code, invalidNumber.Body.String())
	}
	card, err := test.server.resourceCatalog.SyncObservation(t.Context(), resourcecatalog.CardObservation{
		StableContainerKey: "wwan7/test", DeviceID: "wwan7", CardPresent: true, ProfilesComplete: true,
		Profiles: []resourcecatalog.ProfileObservation{{ICCID: "8944000000000000012", IMSI: "234330000000015", Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	profileID := card.Profiles[0].ID
	if err := test.db.Create(&db.SIMSubscription{IMSI: "234330000000015", CurrentICCID: "8944000000000000012", PhoneNumber: "+447700900123"}).Error; err != nil {
		t.Fatal(err)
	}
	detected := resourceRequest(test.router, "admin", http.MethodGet, "/api/cards", "")
	if detected.Code != http.StatusOK || !strings.Contains(detected.Body.String(), `"detected_number":"+447700900123"`) {
		t.Fatalf("device number options status=%d body=%s", detected.Code, detected.Body.String())
	}
	wrongNumber := resourceRequest(test.router, "admin", http.MethodPost, "/api/phone-numbers", `{"subscription_profile_id":"`+profileID+`","e164":"+12025550100"}`)
	if wrongNumber.Code != http.StatusBadRequest {
		t.Fatalf("mismatched device number status=%d body=%s", wrongNumber.Code, wrongNumber.Body.String())
	}
	validNumber := resourceRequest(test.router, "admin", http.MethodPost, "/api/phone-numbers", `{"subscription_profile_id":"`+profileID+`","status":"available"}`)
	if validNumber.Code != http.StatusCreated {
		t.Fatalf("valid number status=%d body=%s", validNumber.Code, validNumber.Body.String())
	}
	var numberPayload struct {
		Number resourcecatalog.PhoneNumber `json:"phone_number"`
	}
	if err := json.Unmarshal(validNumber.Body.Bytes(), &numberPayload); err != nil {
		t.Fatal(err)
	}
	if numberPayload.Number.E164 != "+447700900123" || numberPayload.Number.SubscriptionProfileID == nil || *numberPayload.Number.SubscriptionProfileID != profileID {
		t.Fatalf("number did not use the detected profile and number: %+v", numberPayload.Number)
	}
	numberAgain := resourceRequest(test.router, "admin", http.MethodPost, "/api/phone-numbers", `{"subscription_profile_id":"`+profileID+`"}`)
	if numberAgain.Code != http.StatusCreated || !strings.Contains(numberAgain.Body.String(), numberPayload.Number.ID) {
		t.Fatalf("repeat import status=%d body=%s", numberAgain.Code, numberAgain.Body.String())
	}
	updateNumber := resourceRequest(test.router, "admin", http.MethodPost, "/api/phone-numbers", `{"id":"`+numberPayload.Number.ID+`","e164":"+12025550100"}`)
	if updateNumber.Code != http.StatusBadRequest {
		t.Fatalf("number identity update status=%d body=%s", updateNumber.Code, updateNumber.Body.String())
	}

	missingMember := resourceRequest(test.router, "admin", http.MethodPut, "/api/number-pools/"+created.Pool.ID+"/members", `{"members":[{"phone_number_id":"missing"}]}`)
	if missingMember.Code != http.StatusBadRequest {
		t.Fatalf("missing member status=%d body=%s", missingMember.Code, missingMember.Body.String())
	}
	legacyNumber, err := test.server.resourceCatalog.UpsertPhoneNumber(t.Context(), test.admin.ID, resourcecatalog.PhoneNumberInput{
		SubscriptionProfileID: profileID, E164: "+12025550100",
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyMember := resourceRequest(test.router, "admin", http.MethodPut, "/api/number-pools/"+created.Pool.ID+"/members", `{"members":[{"phone_number_id":"`+legacyNumber.ID+`"}]}`)
	if legacyMember.Code != http.StatusBadRequest {
		t.Fatalf("unverified legacy member status=%d body=%s", legacyMember.Code, legacyMember.Body.String())
	}
	validMember := resourceRequest(test.router, "admin", http.MethodPut, "/api/number-pools/"+created.Pool.ID+"/members", `{"members":[{"phone_number_id":"`+numberPayload.Number.ID+`"}]}`)
	if validMember.Code != http.StatusOK {
		t.Fatalf("valid member status=%d body=%s", validMember.Code, validMember.Body.String())
	}
	retiredGrant := resourceRequest(test.router, "admin", http.MethodPut, "/api/number-pools/"+created.Pool.ID+"/users", `{"users":[{"user_id":"`+test.member.ID+`"}]}`)
	if retiredGrant.Code != http.StatusGone || !strings.Contains(retiredGrant.Body.String(), "number_pool_grants_retired") {
		t.Fatalf("legacy grant route status=%d body=%s", retiredGrant.Code, retiredGrant.Body.String())
	}

	invalidPolicy := resourceRequest(test.router, "admin", http.MethodPost, "/api/dispatch-policies", `{"number_pool_id":"`+created.Pool.ID+`","name":"default","config_json":"{"}`)
	if invalidPolicy.Code != http.StatusBadRequest {
		t.Fatalf("invalid policy status=%d body=%s", invalidPolicy.Code, invalidPolicy.Body.String())
	}
	validPolicy := resourceRequest(test.router, "admin", http.MethodPost, "/api/dispatch-policies", `{"number_pool_id":"`+created.Pool.ID+`","name":"default","config":{"rejection_threshold":3,"disable_scope":"card","timezone":"Asia/Shanghai","restore_time":"00:00"}}`)
	if validPolicy.Code != http.StatusCreated {
		t.Fatalf("valid policy status=%d body=%s", validPolicy.Code, validPolicy.Body.String())
	}
	policies := resourceRequest(test.router, "admin", http.MethodGet, "/api/dispatch-policies", "")
	if policies.Code != http.StatusOK || !strings.Contains(policies.Body.String(), `"rejection_threshold":3`) || !strings.Contains(policies.Body.String(), `"pool_name":"pool"`) {
		t.Fatalf("policies status=%d body=%s", policies.Code, policies.Body.String())
	}

	if response := resourceRequest(test.router, "member", http.MethodGet, "/api/audit-events", ""); response.Code != http.StatusForbidden {
		t.Fatalf("member audit status=%d body=%s", response.Code, response.Body.String())
	}
	audit := resourceRequest(test.router, "admin", http.MethodGet, "/api/audit-events?limit=20", "")
	if audit.Code != http.StatusOK || !strings.Contains(audit.Body.String(), "number_pool.created") {
		t.Fatalf("audit status=%d body=%s", audit.Code, audit.Body.String())
	}
}

func TestCallRecordsAreScopedToCurrentUser(t *testing.T) {
	test := newResourceAPITest(t)
	store := db.NewVoiceCallStore(test.db)
	now := time.Now().UTC().Truncate(time.Second)
	for _, record := range []phone.CallRecord{
		{CallID: "member-call", DeviceID: "dev-1", UserID: test.member.ID, Direction: "outbound", Peer: "+12025550101", Status: phone.StatusCompleted, StartedAt: now},
		{CallID: "admin-call", DeviceID: "dev-2", UserID: test.admin.ID, Direction: "outbound", Peer: "+12025550102", Status: phone.StatusFailed, StartedAt: now.Add(-time.Minute)},
	} {
		if err := store.Upsert(t.Context(), record); err != nil {
			t.Fatal(err)
		}
	}

	member := resourceRequest(test.router, "member", http.MethodGet, "/api/call-records", "")
	if member.Code != http.StatusOK || !strings.Contains(member.Body.String(), "member-call") || strings.Contains(member.Body.String(), "admin-call") {
		t.Fatalf("member records status=%d body=%s", member.Code, member.Body.String())
	}
	admin := resourceRequest(test.router, "admin", http.MethodGet, "/api/call-records", "")
	if admin.Code != http.StatusOK || strings.Contains(admin.Body.String(), "member-call") || !strings.Contains(admin.Body.String(), "admin-call") {
		t.Fatalf("admin records status=%d body=%s", admin.Code, admin.Body.String())
	}
	invalidLimit := resourceRequest(test.router, "admin", http.MethodGet, "/api/call-records?limit=0", "")
	if invalidLimit.Code != http.StatusBadRequest {
		t.Fatalf("invalid limit status=%d body=%s", invalidLimit.Code, invalidLimit.Body.String())
	}
}

func TestCallHistoryFiltersApplyToOwnedHistoryBeforePagination(t *testing.T) {
	test := newResourceAPITest(t)
	store := db.NewVoiceCallStore(test.db)
	start := time.Date(2026, time.November, 30, 12, 0, 0, 0, time.UTC)
	number := resourcecatalog.PhoneNumber{ID: "owned-number-resource", E164: "+12025550123"}
	pool := resourcecatalog.NumberPool{ID: "shared-pool", Name: "Shared pool"}
	if err := test.db.Create(&number).Error; err != nil {
		t.Fatal(err)
	}
	if err := test.db.Create(&pool).Error; err != nil {
		t.Fatal(err)
	}
	base := phone.CallRecord{
		UserID: test.member.ID, DeviceID: "shared-device", PoolID: pool.ID, CardID: "shared-card",
		ProfileID: "shared-profile", NumberID: number.ID, Direction: "outbound", Status: phone.StatusCompleted,
	}
	insert := func(id, owner string, at time.Time, change func(*phone.CallRecord)) {
		t.Helper()
		record := base
		record.CallID, record.UserID, record.StartedAt = id, owner, at
		if change != nil {
			change(&record)
		}
		if err := store.Upsert(t.Context(), record); err != nil {
			t.Fatal(err)
		}
	}
	insert("owned-start", test.member.ID, start.In(time.FixedZone("UTC+8", 8*3600)), nil)
	insert("owned-middle", test.member.ID, start.Add(time.Minute), func(r *phone.CallRecord) { r.SourceNumber = number.E164 })
	insert("owned-at-end", test.member.ID, start.Add(2*time.Minute), nil)
	insert("owned-inbound", test.member.ID, start, func(r *phone.CallRecord) {
		r.Direction, r.Peer = "inbound", "+12025550155"
	})
	insert("foreign-match", test.admin.ID, start.Add(time.Minute), nil)
	insert("foreign-option", test.admin.ID, start, func(r *phone.CallRecord) {
		r.DeviceID, r.PoolID, r.SourceNumber = "foreign-device", "foreign-pool", "+12025550199"
	})
	insert("unclaimed", "", start, nil)

	query := url.Values{
		"limit": {"1"}, "resource_type": {"profile"}, "resource_id": {"shared-profile"},
		"pool_id": {pool.ID}, "caller": {number.E164}, "user_id": {test.admin.ID},
		"started_from": {start.Format(time.RFC3339)}, "started_to": {start.Add(2 * time.Minute).Format(time.RFC3339)},
	}
	for i, expected := range []string{`"call_id":"owned-middle"`, `"call_id":"owned-start"`} {
		query.Set("offset", fmt.Sprint(i))
		response := resourceRequest(test.router, "member", http.MethodGet, "/api/call-records?"+query.Encode(), "")
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, expected) ||
			!strings.Contains(body, fmt.Sprintf(`"has_more":%t`, i == 0)) || strings.Contains(body, "foreign-") {
			t.Fatalf("page %d status=%d body=%s", i, response.Code, body)
		}
	}
	response := resourceRequest(test.router, "member", http.MethodGet, "/api/call-records?caller=%2B12025550155", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "owned-inbound") {
		t.Fatalf("inbound caller filter status=%d body=%s", response.Code, response.Body.String())
	}
	filters := resourceRequest(test.router, "member", http.MethodGet, "/api/call-records/filters", "")
	body := filters.Body.String()
	for _, expected := range []string{"shared-device", "Shared pool", "shared-profile", number.E164, "+12025550155"} {
		if filters.Code != http.StatusOK || !strings.Contains(body, expected) {
			t.Fatalf("missing %s; status=%d body=%s", expected, filters.Code, body)
		}
	}
	if strings.Contains(body, "foreign-") || strings.Contains(body, "+12025550199") {
		t.Fatalf("leaked another user's filter options: %s", body)
	}
	for _, query := range []string{"resource_type=unknown&resource_id=id", "resource_type=device", "offset=-1",
		"started_from=2026-11-30T12%3A00%3A00", "started_from=2026-12-01T00%3A00%3A00Z&started_to=2026-11-30T00%3A00%3A00Z"} {
		response := resourceRequest(test.router, "member", http.MethodGet, "/api/call-records?"+query, "")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("query %s status=%d body=%s", query, response.Code, response.Body.String())
		}
	}
}
