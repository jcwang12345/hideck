package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/billing"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
)

func TestBillingMemberCanRotateBoundSources(t *testing.T) {
	test := newResourceAPITest(t)
	ctx := t.Context()
	s := test.server
	var err error
	now := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	s.billing, err = billing.New(test.db, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	s.pool = &device.Pool{}
	s.phone = &phone.Service{}
	pool, err := s.resourceCatalog.CreateNumberPool(ctx, test.admin.ID, resourcecatalog.CreateNumberPoolInput{Name: "billing lines"})
	if err != nil {
		t.Fatal(err)
	}
	profile := resourcecatalog.SubscriptionProfile{ID: "billing-test-profile"}
	if err := test.db.Create(&profile).Error; err != nil {
		t.Fatal(err)
	}
	var members []resourcecatalog.PoolMemberInput
	var lines []billing.Line
	for index, e164 := range []string{"+12025550161", "+12025550162", "+12025550163"} {
		number, err := s.resourceCatalog.UpsertPhoneNumber(ctx, test.admin.ID, resourcecatalog.PhoneNumberInput{
			E164: e164, SubscriptionProfileID: profile.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, resourcecatalog.PoolMemberInput{PhoneNumberID: number.ID})
		if index < 2 {
			lines = append(lines, billing.Line{PoolID: pool.ID, NumberID: number.ID})
		}
	}
	if _, err := s.resourceCatalog.ReplacePoolMembers(ctx, test.admin.ID, pool.ID, members); err != nil {
		t.Fatal(err)
	}
	if _, err := s.resourceCatalog.ReplacePoolUsers(ctx, test.admin.ID, pool.ID, []resourcecatalog.PoolUserInput{
		{UserID: test.member.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if access, views, err := s.memberPoolViews(ctx, test.member.ID); err != nil || access.Managed || len(views) != 1 || len(views[0].Members) != 3 {
		t.Fatalf("existing legacy grant before first package: access=%+v pools=%+v err=%v", access, views, err)
	}
	router := gin.New()
	group := router.Group("/api")
	group.Use(func(c *gin.Context) {
		user := test.member
		if c.GetHeader("X-Test-Principal") == "admin" {
			user = test.admin
		}
		installPrincipal(c, identity.Principal{UserID: user.ID, Role: user.Role}, identity.WebSession{})
		c.Next()
	})
	s.registerBillingRoutes(group)
	s.registerDispatchRoutes(group)
	s.registerPhoneRoutes(group)
	dial := func(numberID string) *httptest.ResponseRecorder {
		t.Helper()
		request, err := json.Marshal(dispatchCallRequest{PoolID: pool.ID, Callee: "+12025550165", MediaID: "test-media", NumberID: numberID})
		if err != nil {
			t.Fatal(err)
		}
		return resourceRequest(router, "member", http.MethodPost, "/api/phone/call-requests", string(request))
	}
	checkNoActivePlan := func() {
		t.Helper()
		status := resourceRequest(router, "member", http.MethodGet, "/api/phone/dispatch-status", "")
		var payload struct {
			Authorized bool `json:"authorized"`
			Lines      []struct{ ID string }
		}
		if err := json.Unmarshal(status.Body.Bytes(), &payload); status.Code != http.StatusOK || err != nil || payload.Authorized || len(payload.Lines) != 0 {
			t.Fatalf("unsubscribed status: %d %s", status.Code, status.Body.String())
		}
		for _, numberID := range []string{"", members[0].PhoneNumberID} {
			response := dial(numberID)
			var body struct{ Code string }
			if response.Code != http.StatusForbidden || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Code != "subscription_inactive" {
				t.Fatalf("unsubscribed dial: %d %s", response.Code, response.Body.String())
			}
		}
		active, err := s.dispatcher.ActiveLeases(ctx)
		if err != nil || len(active) != 0 {
			t.Fatalf("rejected dial reserved a line: %+v, %v", active, err)
		}
		if err := s.billing.Capture(ctx, test.member.ID, pool.ID, members[0].PhoneNumberID, "unsubscribed", true); !errors.Is(err, billing.ErrSubscriptionInactive) {
			t.Fatalf("capture without an active plan: %v", err)
		}
	}
	checkNoActivePlan()

	billingService := s.billing
	s.billing = nil
	if response := dial(members[0].PhoneNumberID); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("dial without a billing service: %d %s", response.Code, response.Body.String())
	}
	s.billing = billingService

	plans := resourceRequest(router, "admin", http.MethodGet, "/api/billing/plans", "")
	if plans.Code != http.StatusOK {
		t.Fatalf("plan catalog: %d %s", plans.Code, plans.Body.String())
	}
	input, err := json.Marshal(billing.Assignment{
		PlanID: "monthly-usage", StartsOn: "2026-11-27", EndsOn: "2026-11-30",
		Lines: lines,
	})
	if err != nil {
		t.Fatal(err)
	}
	assign := resourceRequest(router, "admin", http.MethodPost, "/api/billing/users/"+test.member.ID, string(input))
	if assign.Code != http.StatusCreated {
		t.Fatalf("assignment HTTP %d: %s", assign.Code, assign.Body.String())
	}
	checkNoActivePlan()
	now = now.AddDate(0, 0, 1)
	access := resourceRequest(router, "member", http.MethodGet, "/api/phone/dispatch-status", "")
	var allowed struct {
		Authorized     bool `json:"authorized"`
		Managed        bool `json:"managed"`
		CountryRouting bool `json:"country_routing"`
		Lines          []struct{ ID string }
		NextNumberID   *string `json:"next_number_id"`
	}
	if err := json.Unmarshal(access.Body.Bytes(), &allowed); access.Code != http.StatusOK || err != nil ||
		!allowed.Authorized || !allowed.Managed || !allowed.CountryRouting || len(allowed.Lines) != 2 || allowed.NextNumberID == nil || *allowed.NextNumberID != "" {
		t.Fatalf("member line access HTTP %d: %s", access.Code, access.Body.String())
	}
	_, views, err := s.memberPoolViews(ctx, test.member.ID)
	if err != nil || len(views) != 1 || len(views[0].Members) != 2 {
		t.Fatalf("inbound/SMS pool projection: %+v, %v", views, err)
	}
	for _, trial := range []struct {
		numberID string
		status   int
		code     string
	}{
		{"", http.StatusConflict, "destination_country_unavailable"},
		{members[2].PhoneNumberID, http.StatusForbidden, "number_not_bound"},
		{lines[0].NumberID, http.StatusConflict, "no_resource"},
	} {
		response := dial(trial.numberID)
		var body struct{ Code string }
		if response.Code != trial.status || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Code != trial.code {
			t.Fatalf("dial using %q: %d %s", trial.numberID, response.Code, response.Body.String())
		}
	}
	if response := resourceRequest(router, "member", http.MethodPost, "/api/phone/call-requests", `{"callee":"2025550165","media_id":"test-media"}`); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "destination_country_unavailable") {
		t.Fatalf("national destination with one authorized region: %d %s", response.Code, response.Body.String())
	}
	if response := resourceRequest(router, "member", http.MethodPost, "/api/phone/call-requests", `{"callee":"+60123456789","media_id":"test-media"}`); response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "destination_country_unbound") {
		t.Fatalf("automatic selection outside authorized country: %d %s", response.Code, response.Body.String())
	}
	routing := "/api/billing/users/" + test.member.ID + "/routing"
	if response := resourceRequest(router, "member", http.MethodPatch, routing, `{"country_routing":true}`); response.Code != http.StatusForbidden {
		t.Fatalf("member routing update: %d", response.Code)
	}
	if response := resourceRequest(router, "admin", http.MethodPatch, routing, `{"country_routing":true}`); response.Code != http.StatusOK {
		t.Fatalf("enable country routing: %d %s", response.Code, response.Body.String())
	}
	status := resourceRequest(router, "member", http.MethodGet, "/api/phone/dispatch-status", "")
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"country_routing":true`) || !strings.Contains(status.Body.String(), `"region":"US"`) {
		t.Fatalf("country routing status: %d %s", status.Code, status.Body.String())
	}
	if response := dial(""); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "destination_country_unavailable") {
		t.Fatalf("offline US pool: %d %s", response.Code, response.Body.String())
	}
	if response := resourceRequest(router, "member", http.MethodPost, "/api/phone/call-requests", `{"callee":"+60123456789","media_id":"test-media"}`); response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "destination_country_unbound") {
		t.Fatalf("MY destination without a bound line: %d %s", response.Code, response.Body.String())
	}
	const canadianDial = `{"callee":"+14165550123","media_id":"test-media"}`
	if response := resourceRequest(router, "member", http.MethodPost, "/api/phone/call-requests", canadianDial); response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "destination_country_unbound") {
		t.Fatalf("Canada must require explicit authorization: %d %s", response.Code, response.Body.String())
	}
	var history struct {
		Records []phone.CallRecord `json:"records"`
	}
	const historyPath = "/api/phone/history?offset=0&limit=50"
	if response := resourceRequest(router, "member", http.MethodGet, historyPath, ""); response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &history) != nil || len(history.Records) == 0 {
		t.Fatalf("member App history: %d %s", response.Code, response.Body.String())
	}
	record := history.Records[0]
	if record.Peer != "+14165550123" || record.Status != phone.StatusFailed || record.EndReason != "destination_country_unbound" ||
		record.OutcomeKind != phone.OutcomeNotPlaced || record.AnsweredAt != nil || record.EndedAt == nil || record.RequestID != "" {
		t.Fatalf("latest rejected dial should appear as one unbilled attempt: %+v", record)
	}
	if response := resourceRequest(router, "admin", http.MethodGet, historyPath, ""); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"records":[]`) {
		t.Fatalf("attempt leaked into another account's history: %d %s", response.Code, response.Body.String())
	}
	if response := resourceRequest(router, "admin", http.MethodPatch, routing, `{"canada_from_us":true}`); response.Code != http.StatusOK {
		t.Fatalf("enable US to Canada: %d %s", response.Code, response.Body.String())
	}
	status = resourceRequest(router, "member", http.MethodGet, "/api/phone/dispatch-status", "")
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"region":"CA"`) {
		t.Fatalf("Canadian destination should appear after authorization: %d %s", status.Code, status.Body.String())
	}
	if response := resourceRequest(router, "member", http.MethodPost, "/api/phone/call-requests", canadianDial); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "destination_country_unavailable") {
		t.Fatalf("authorized Canadian dial should reach availability check: %d %s", response.Code, response.Body.String())
	}
	if response := resourceRequest(router, "admin", http.MethodPatch, routing, `{"canada_from_us":false}`); response.Code != http.StatusOK {
		t.Fatalf("disable US to Canada: %d %s", response.Code, response.Body.String())
	}
	const jamaicanDial = `{"callee":"+18765550123","destination_region":"US","media_id":"test-media"}`
	if response := resourceRequest(router, "admin", http.MethodPatch, routing, `{"nanp_only":true}`); response.Code != http.StatusOK {
		t.Fatalf("enable +1 routing: %d %s", response.Code, response.Body.String())
	}
	status = resourceRequest(router, "member", http.MethodGet, "/api/phone/dispatch-status", "")
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"name":"北美编号区"`) {
		t.Fatalf("+1 calling group should appear: %d %s", status.Code, status.Body.String())
	}
	if response := resourceRequest(router, "member", http.MethodPost, "/api/phone/call-requests", jamaicanDial); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "destination_country_unavailable") {
		t.Fatalf("+1 dial should reach availability check regardless of selected region: %d %s", response.Code, response.Body.String())
	}
	if response := resourceRequest(router, "member", http.MethodPost, "/api/phone/call-requests", `{"callee":"+442079460123","media_id":"test-media"}`); response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "destination_not_allowed") {
		t.Fatalf("non-+1 destination should be denied: %d %s", response.Code, response.Body.String())
	}
	if response := resourceRequest(router, "admin", http.MethodPatch, routing, `{"nanp_only":false}`); response.Code != http.StatusOK {
		t.Fatalf("disable +1 routing: %d %s", response.Code, response.Body.String())
	}
	if response := resourceRequest(router, "admin", http.MethodPatch, routing, `{"country_routing":false}`); response.Code != http.StatusOK {
		t.Fatalf("disable country routing: %d %s", response.Code, response.Body.String())
	}
	var created struct{ Subscription billing.Subscription }
	if err := json.Unmarshal(assign.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	list := resourceRequest(router, "admin", http.MethodGet, "/api/billing/subscriptions?month=2026-11", "")
	var statements struct {
		Subscriptions []billing.SubscriptionStatement
	}
	if err := json.Unmarshal(list.Body.Bytes(), &statements); list.Code != http.StatusOK || err != nil || len(statements.Subscriptions) != 1 ||
		statements.Subscriptions[0].ID != created.Subscription.ID || statements.Subscriptions[0].Status != "active" ||
		statements.Subscriptions[0].EndsOn != "2026-11-30" || statements.Subscriptions[0].MonthlyCents != 3000 {
		t.Fatalf("subscription list HTTP %d: %s", list.Code, list.Body.String())
	}
	if response := resourceRequest(router, "member", http.MethodGet, "/api/billing/subscriptions", ""); response.Code != http.StatusForbidden {
		t.Fatalf("member subscription list HTTP %d", response.Code)
	}
	const cardReport = "/api/billing/card-invoices?month=2026-11"
	response := resourceRequest(router, "admin", http.MethodGet, cardReport, "")
	var cardInvoices struct{ Invoices []billing.CardInvoice }
	if err := json.Unmarshal(response.Body.Bytes(), &cardInvoices); response.Code != http.StatusOK || err != nil ||
		len(cardInvoices.Invoices) != 1 || cardInvoices.Invoices[0].Key != "user-fee" || cardInvoices.Invoices[0].MonthlyCents != 3000 {
		t.Fatalf("card invoices HTTP %d: %s (%v)", response.Code, response.Body.String(), err)
	}
	if csv := resourceRequest(router, "admin", http.MethodGet, cardReport+"&format=csv", ""); csv.Code != http.StatusOK ||
		!strings.Contains(csv.Body.String(), "账号月费") {
		t.Fatalf("card invoice CSV HTTP %d: %s", csv.Code, csv.Body.String())
	}
	if response := resourceRequest(router, "member", http.MethodGet, cardReport, ""); response.Code != http.StatusForbidden {
		t.Fatalf("member card invoices HTTP %d", response.Code)
	}
	path := "/api/billing/users/" + test.member.ID + "/subscriptions/" + created.Subscription.ID
	updatedPricing := created.Subscription.Pricing
	updatedPricing.MonthlyCents, updatedPricing.MinuteCents = 20000, 0
	correction, err := json.Marshal(billing.Assignment{
		Name: "修正套餐", Pricing: &updatedPricing, StartsOn: "2026-11-27", EndsOn: "2026-12-01", Lines: lines,
	})
	if err != nil {
		t.Fatal(err)
	}
	if response := resourceRequest(router, "admin", http.MethodPatch, path, string(correction)); response.Code != http.StatusOK {
		t.Fatalf("edit subscription HTTP %d: %s", response.Code, response.Body.String())
	}
	if response := resourceRequest(router, "member", http.MethodDelete, path, ""); response.Code != http.StatusForbidden {
		t.Fatalf("member delete subscription HTTP %d", response.Code)
	}
	if err := s.billing.Capture(ctx, test.member.ID, pool.ID, lines[0].NumberID, "subscription-in-use", true); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		response := resourceRequest(router, "admin", method, path, string(correction))
		var body struct{ Code string }
		if response.Code != http.StatusConflict || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Code != "subscription_used" {
			t.Fatalf("%s used subscription HTTP %d: %s", method, response.Code, response.Body.String())
		}
	}
	used := resourceRequest(router, "admin", http.MethodGet, "/api/billing/subscriptions", "")
	if err := json.Unmarshal(used.Body.Bytes(), &statements); used.Code != http.StatusOK || err != nil || len(statements.Subscriptions) != 1 ||
		!statements.Subscriptions[0].HasUsage || statements.Subscriptions[0].PlanName != "修正套餐" ||
		statements.Subscriptions[0].MonthlyCents != 2667 || statements.Subscriptions[0].Pricing.MinuteCents != 0 {
		t.Fatalf("used subscription list HTTP %d: %s", used.Code, used.Body.String())
	}
	started := time.Date(2026, time.November, 27, 16, 7, 8, 0, time.UTC)
	answered := started.Add(19 * time.Second)
	ended := answered.Add(31 * time.Second)
	if err := s.billing.Finalize(ctx, phone.CallRecord{
		CallID: "duration-check", RequestID: "subscription-in-use", UserID: test.member.ID,
		Direction: "outbound", Status: phone.StatusCompleted, StartedAt: started, AnsweredAt: &answered, EndedAt: &ended,
	}); err != nil {
		t.Fatal(err)
	}
	const userReport = "/api/billing/invoices?month=2026-11"
	userResponse := resourceRequest(router, "admin", http.MethodGet, userReport, "")
	var userInvoices struct{ Invoices []billing.Invoice }
	if err := json.Unmarshal(userResponse.Body.Bytes(), &userInvoices); userResponse.Code != http.StatusOK ||
		err != nil || len(userInvoices.Invoices) != 1 || userInvoices.Invoices[0].ConnectedSeconds != 31 ||
		len(userInvoices.Invoices[0].Calls) != 1 || userInvoices.Invoices[0].Calls[0].StartedAt == nil ||
		!userInvoices.Invoices[0].Calls[0].StartedAt.Equal(started) {
		t.Fatalf("user duration HTTP %d: %s (%v)", userResponse.Code, userResponse.Body.String(), err)
	}
	if csv := resourceRequest(router, "admin", http.MethodGet, userReport+"&format=csv", ""); csv.Code != http.StatusOK ||
		!strings.Contains(csv.Body.String(), "应收金额（元）,接通秒数,开始时间（北京时间）") ||
		!strings.Contains(csv.Body.String(), ",0.00,31,2026-11-28 00:07:08") {
		t.Fatalf("user duration CSV HTTP %d: %s", csv.Code, csv.Body.String())
	}
	if csv := resourceRequest(router, "admin", http.MethodGet, cardReport+"&format=csv", ""); csv.Code != http.StatusOK ||
		!strings.Contains(csv.Body.String(), "应收金额（元）,开始时间（北京时间）") ||
		!strings.Contains(csv.Body.String(), ",31,31,0.00,2026-11-28 00:07:08") {
		t.Fatalf("card start time CSV HTTP %d: %s", csv.Code, csv.Body.String())
	}
	end := resourceRequest(router, "admin", http.MethodPost, "/api/billing/users/"+test.member.ID+"/subscriptions/"+created.Subscription.ID+"/end", `{}`)
	if end.Code != http.StatusNoContent {
		t.Fatalf("end package: %d %s", end.Code, end.Body.String())
	}
	checkNoActivePlan()
	if access, views, err := s.memberPoolViews(ctx, test.member.ID); err != nil || !access.Managed || len(views) != 0 {
		t.Fatalf("legacy grant revived after package end: access=%+v pools=%+v err=%v", access, views, err)
	}
	forbidden := resourceRequest(router, "member", http.MethodGet, "/api/billing/invoices", "")
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("member invoice catalog HTTP %d", forbidden.Code)
	}
}
