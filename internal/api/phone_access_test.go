package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/billing"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
)

type scopedPhoneStore struct {
	mu      sync.Mutex
	records map[string]phone.CallRecord
}

func newScopedPhoneStore() *scopedPhoneStore {
	return &scopedPhoneStore{records: make(map[string]phone.CallRecord)}
}

func (store *scopedPhoneStore) Upsert(_ context.Context, record phone.CallRecord) error {
	store.mu.Lock()
	store.records[record.CallID] = record
	store.mu.Unlock()
	return nil
}

func (store *scopedPhoneStore) List(_ context.Context, limit int) ([]phone.CallRecord, error) {
	return store.list("", limit), nil
}

func (store *scopedPhoneStore) ListByUser(_ context.Context, userID string, limit int) ([]phone.CallRecord, error) {
	return store.list(userID, limit), nil
}

func (store *scopedPhoneStore) list(userID string, limit int) []phone.CallRecord {
	store.mu.Lock()
	defer store.mu.Unlock()
	result := make([]phone.CallRecord, 0, len(store.records))
	for _, record := range store.records {
		if userID != "" && record.UserID != userID {
			continue
		}
		result = append(result, record)
		if limit > 0 && len(result) == limit {
			break
		}
	}
	return result
}

func (store *scopedPhoneStore) Delete(_ context.Context, ids []uint64) ([]phone.CallRecord, error) {
	return store.delete("", ids), nil
}

func (store *scopedPhoneStore) DeleteByUser(_ context.Context, userID string, ids []uint64) ([]phone.CallRecord, error) {
	return store.delete(userID, ids), nil
}

func (store *scopedPhoneStore) delete(userID string, ids []uint64) []phone.CallRecord {
	store.mu.Lock()
	defer store.mu.Unlock()
	wanted := make(map[uint64]struct{}, len(ids))
	for _, id := range ids {
		wanted[id] = struct{}{}
	}
	deleted := make([]phone.CallRecord, 0, len(ids))
	for callID, record := range store.records {
		if _, ok := wanted[record.ID]; !ok || userID != "" && record.UserID != userID {
			continue
		}
		deleted = append(deleted, record)
		delete(store.records, callID)
	}
	return deleted
}

func (store *scopedPhoneStore) FindRecording(_ context.Context, name, userID string) (phone.CallRecord, bool, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, record := range store.records {
		if record.RecordingName == name && (userID == "" || record.UserID == userID) {
			return record, true, nil
		}
	}
	return phone.CallRecord{}, false, nil
}

func (*scopedPhoneStore) AbandonIncomplete(context.Context, time.Time, string) error { return nil }

type inboundRouteGateway struct {
	phoneRouteGatewayStub
	answered atomic.Int32
	rejected atomic.Int32
}

func (g *inboundRouteGateway) AnswerIncomingCall(_ context.Context, req voicehost.AnswerRequest) (voicehost.AnswerResult, error) {
	g.answered.Add(1)
	g.emit(voicehost.CallEvent{Type: "CallAnswered", CallID: req.CallID, DeviceID: req.DeviceID, Time: time.Now()})
	return voicehost.AnswerResult{CallID: req.CallID}, nil
}

func (g *inboundRouteGateway) RejectIncomingCall(voicehost.RejectRequest) error {
	g.rejected.Add(1)
	return nil
}

func (g *inboundRouteGateway) HangupCall(ctx context.Context, deviceID, callID string) error {
	if err := g.phoneRouteGatewayStub.HangupCall(ctx, deviceID, callID); err != nil {
		return err
	}
	g.emit(voicehost.CallEvent{Type: "CallFinalized", DeviceID: deviceID, CallID: callID})
	return nil
}

func TestPhonePoolIncomingRoutesAndExclusiveControl(t *testing.T) {
	fixture := newResourceAPITest(t)
	catalog := fixture.server.resourceCatalog
	ctx := t.Context()
	const iccid, callee = "89010000001", "+12025550123"
	card, err := catalog.SyncObservation(ctx, resourcecatalog.CardObservation{
		StableContainerKey: "reader", CardPresent: true, PhysicalUICCConfirmed: true, ProfilesComplete: true,
		Profiles: []resourcecatalog.ProfileObservation{{ICCID: iccid, Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	number, err := catalog.UpsertPhoneNumber(ctx, fixture.admin.ID, resourcecatalog.PhoneNumberInput{
		SubscriptionProfileID: card.Profiles[0].ID, E164: callee,
	})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := catalog.CreateNumberPool(ctx, fixture.admin.ID, resourcecatalog.CreateNumberPoolInput{Name: "incoming"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.ReplacePoolMembers(ctx, fixture.admin.ID, pool.ID, []resourcecatalog.PoolMemberInput{{PhoneNumberID: number.ID}}); err != nil {
		t.Fatal(err)
	}
	secondMember, err := fixture.server.identityService.CreateUser(ctx, "member-b", "MemberPassword9!", identity.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.ReplacePoolUsers(ctx, fixture.admin.ID, pool.ID, []resourcecatalog.PoolUserInput{
		{UserID: fixture.member.ID}, {UserID: secondMember.ID},
	}); err != nil {
		t.Fatal(err)
	}
	gateway := &inboundRouteGateway{}
	service, err := phone.NewService(phone.ServiceOptions{
		Gateway: gateway, Store: newScopedPhoneStore(), WebRTCUDPAddress: "127.0.0.1:0",
		ResolveICCID: func(string) string { return iccid },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := service.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	fixture.server.phone = service
	member := phonePrincipalRouter(fixture.server, identity.Principal{UserID: fixture.member.ID, Role: identity.RoleMember})
	other := phonePrincipalRouter(fixture.server, identity.Principal{UserID: secondMember.ID, Role: identity.RoleMember})
	denied := phonePrincipalRouter(fixture.server, identity.Principal{UserID: "no-grant", Role: identity.RoleMember})
	ring := func(id string) {
		gateway.incoming(voicehost.IncomingCall{
			CallID: id, DeviceID: "radio", Callee: "tel:" + callee, Caller: "+12025550199", OfferSDP: apiPhonePlainSDP,
		})
	}
	ring("ring-1")
	for _, check := range []struct {
		router  http.Handler
		visible bool
	}{{member, true}, {other, true}, {denied, false}} {
		got := performPrincipalPhoneRequest(check.router, http.MethodGet, "/api/phone/calls/active", nil)
		if got.Code != http.StatusOK || bytes.Contains(got.Body.Bytes(), []byte("ring-1")) != check.visible {
			t.Fatalf("active status=%d body=%s expected visibility=%v", got.Code, got.Body.String(), check.visible)
		}
	}
	if got := performPrincipalPhoneRequest(denied, http.MethodPost, "/api/phone/calls/ring-1/reject", map[string]string{}); got.Code != http.StatusForbidden {
		t.Fatalf("ungranted reject = %d", got.Code)
	}
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for _, router := range []http.Handler{member, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- performPrincipalPhoneRequest(router, http.MethodPost, "/api/phone/calls/ring-1/reject", map[string]string{}).Code
		}()
	}
	wg.Wait()
	first, second := <-codes, <-codes
	if first+second != http.StatusNoContent+http.StatusForbidden || gateway.rejected.Load() != 1 {
		t.Fatalf("competing rejects: %d %d, gateway=%d", first, second, gateway.rejected.Load())
	}
	ring("ring-2")
	offer, closePeer := browserPhoneOffer(t)
	defer closePeer()
	response := performPrincipalPhoneRequest(member, http.MethodPost, "/api/phone/media", map[string]string{"sdp": offer})
	var media phone.MediaAnswer
	if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &media) != nil {
		t.Fatalf("media status=%d body=%s", response.Code, response.Body.String())
	}
	answer := httptest.NewRequest(http.MethodPost, "/api/phone/calls/ring-2/answer", bytes.NewReader([]byte(`{"media_id":"`+media.MediaID+`"}`)))
	answer.Header.Set("Content-Type", "application/json")
	answer.Header.Set("X-Phone-Lease", media.Lease)
	answered := httptest.NewRecorder()
	member.ServeHTTP(answered, answer)
	if answered.Code != http.StatusOK || gateway.answered.Load() != 1 || !bytes.Contains(answered.Body.Bytes(), []byte(`"status":"connected"`)) {
		t.Fatalf("answer status=%d body=%s", answered.Code, answered.Body.String())
	}
	if got := performPrincipalPhoneRequest(other, http.MethodGet, "/api/phone/calls/active", nil); got.Code != http.StatusOK || bytes.Contains(got.Body.Bytes(), []byte("ring-2")) {
		t.Fatalf("call owned by other member: status=%d body=%s", got.Code, got.Body.String())
	}
	gateway.emit(voicehost.CallEvent{Type: "CallEnded", CallID: "ring-2", DeviceID: "radio", Time: time.Now()})

	fixture.server.billing, err = billing.New(fixture.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	fixture.server.pool = &device.Pool{}
	admin := phonePrincipalRouter(fixture.server, identity.Principal{UserID: fixture.admin.ID, Role: identity.RoleAdmin})
	for _, router := range []*gin.Engine{admin, member, other} {
		fixture.server.registerBillingRoutes(router.Group("/api"))
		fixture.server.registerDispatchRoutes(router.Group("/api"))
	}
	input := billing.Assignment{
		PlanID: "monthly-number", StartsOn: time.Now().In(fixture.server.billing.Location()).Format("2006-01-02"),
		Lines: []billing.Line{{PoolID: pool.ID, NumberID: number.ID}}, IncomingNumberIDs: []string{number.ID},
	}
	if _, err := fixture.server.billing.Assign(ctx, fixture.member.ID, input); err != nil {
		t.Fatal(err)
	}
	input.IncomingNumberIDs = nil
	outboundOnly, err := fixture.server.billing.Assign(ctx, secondMember.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, client := range []http.Handler{member, other} {
		got := performPrincipalPhoneRequest(client, http.MethodGet, "/api/phone/dispatch-status", nil)
		if got.Code != http.StatusOK || !bytes.Contains(got.Body.Bytes(), []byte(`"authorized":true`)) || !bytes.Contains(got.Body.Bytes(), []byte(number.ID)) {
			t.Fatalf("shared outbound line: %d %s", got.Code, got.Body.String())
		}
	}

	// Both client types consume the same scoped event stream and active-call snapshot.
	subscribe := func(router *gin.Engine) <-chan phone.Event {
		t.Helper()
		var events <-chan phone.Event
		router.GET("/test-incoming-feed", func(c *gin.Context) {
			scope, _, ok := fixture.server.phoneAccess(c)
			if !ok {
				t.Error("phone access failed")
				return
			}
			_, stream, stop, err := service.SubscribeScoped(scope, 0)
			if err != nil {
				t.Error(err)
				return
			}
			t.Cleanup(stop)
			events = stream
		})
		performPrincipalPhoneRequest(router, http.MethodGet, "/test-incoming-feed", nil)
		return events
	}
	web, app := subscribe(member), subscribe(other)
	ring("ring-3")
	select {
	case event := <-web:
		if event.Type != "incoming_call" || event.Call.CallID != "ring-3" {
			t.Fatalf("authorized client's ring: %+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("authorized client missed its ring")
	}
	select {
	case event := <-app:
		t.Fatalf("outbound-only client received event: %+v", event)
	case <-time.After(40 * time.Millisecond):
	}
	for _, check := range []struct {
		router  http.Handler
		visible bool
	}{{member, true}, {other, false}} {
		got := performPrincipalPhoneRequest(check.router, http.MethodGet, "/api/phone/calls/active", nil)
		if got.Code != http.StatusOK || bytes.Contains(got.Body.Bytes(), []byte("ring-3")) != check.visible {
			t.Fatalf("ring snapshot: %d %s", got.Code, got.Body.String())
		}
	}
	for _, action := range []string{"answer", "reject"} {
		got := performPrincipalPhoneRequest(other, http.MethodPost, "/api/phone/calls/ring-3/"+action, map[string]string{})
		if got.Code != http.StatusForbidden {
			t.Fatalf("outbound-only %s: %d %s", action, got.Code, got.Body.String())
		}
	}

	settingsPath := "/api/billing/users/" + secondMember.ID + "/subscriptions/" + outboundOnly.ID + "/incoming-numbers"
	setIncoming := func(router http.Handler, ids []string, want int) {
		t.Helper()
		got := performPrincipalPhoneRequest(router, http.MethodPut, settingsPath, map[string][]string{"incoming_number_ids": ids})
		if got.Code != want {
			t.Fatalf("Set incoming numbers: %d %s", got.Code, got.Body.String())
		}
	}
	setIncoming(other, []string{number.ID}, http.StatusForbidden)
	setIncoming(admin, []string{"not-bound"}, http.StatusBadRequest)
	// An existing usage record must not prevent updating only the ringing preference.
	if err := fixture.db.Create(&billing.CallCharge{RequestID: "used", UserID: secondMember.ID, SubscriptionID: outboundOnly.ID}).Error; err != nil {
		t.Fatal(err)
	}
	setIncoming(admin, []string{number.ID}, http.StatusOK)
	got := performPrincipalPhoneRequest(other, http.MethodGet, "/api/phone/calls/active", nil)
	if !bytes.Contains(got.Body.Bytes(), []byte("ring-3")) {
		t.Fatalf("newly granted client's snapshot: %d %s", got.Code, got.Body.String())
	}
	setIncoming(admin, []string{}, http.StatusOK)
	got = performPrincipalPhoneRequest(other, http.MethodGet, "/api/phone/calls/active", nil)
	if bytes.Contains(got.Body.Bytes(), []byte("ring-3")) {
		t.Fatalf("revoked client's snapshot: %d %s", got.Code, got.Body.String())
	}
}

func TestPhoneRESTMembersCannotSelectLegacyDevicesOrDialDirectly(t *testing.T) {
	server, closeServer := newScopedPhoneServer(t, newScopedPhoneStore())
	defer closeServer()
	member := identity.Principal{UserID: "user-a", Username: "alice", Role: identity.RoleMember}
	memberRouter := phonePrincipalRouter(server, member)

	devices := performPrincipalPhoneRequest(memberRouter, http.MethodGet, "/api/phone/devices", nil)
	if devices.Code != http.StatusForbidden {
		t.Fatalf("member devices status=%d body=%s", devices.Code, devices.Body.String())
	}
	dial := performPrincipalPhoneRequest(memberRouter, http.MethodPost, "/api/phone/calls", map[string]string{
		"device_id": "dev-1", "callee": "18005550100", "media_id": "member-media",
	})
	if dial.Code != http.StatusForbidden {
		t.Fatalf("member legacy dial status=%d body=%s", dial.Code, dial.Body.String())
	}

	adminRouter := phonePrincipalRouter(server, identity.Principal{UserID: "admin-id", Username: "admin", Role: identity.RoleAdmin})
	devices = performPrincipalPhoneRequest(adminRouter, http.MethodGet, "/api/phone/devices", nil)
	if devices.Code != http.StatusOK {
		t.Fatalf("admin devices status=%d body=%s", devices.Code, devices.Body.String())
	}
}

func TestPhoneRESTScopesHistoryDeleteAndRecordingDownloads(t *testing.T) {
	store := newScopedPhoneStore()
	server, closeServer := newScopedPhoneServer(t, store)
	defer closeServer()
	for _, record := range []phone.CallRecord{
		{ID: 1, CallID: "call-a", DeviceID: "dev-a", UserID: "user-a", Status: phone.StatusCompleted, RecordingName: "call_a.mp3"},
		{ID: 2, CallID: "call-b", DeviceID: "dev-b", UserID: "user-b", Status: phone.StatusCompleted, RecordingName: "call_b.mp3"},
	} {
		if err := store.Upsert(context.Background(), record); err != nil {
			t.Fatal(err)
		}
	}
	server.voiceRecordingDirectory = t.TempDir()
	if err := os.WriteFile(filepath.Join(server.voiceRecordingDirectory, "call_a.mp3"), []byte("owned-audio"), 0o600); err != nil {
		t.Fatal(err)
	}

	memberA := phonePrincipalRouter(server, identity.Principal{UserID: "user-a", Username: "alice", Role: identity.RoleMember})
	memberB := phonePrincipalRouter(server, identity.Principal{UserID: "user-b", Username: "bob", Role: identity.RoleMember})
	admin := phonePrincipalRouter(server, identity.Principal{UserID: "admin-id", Username: "admin", Role: identity.RoleAdmin})

	history := performPrincipalPhoneRequest(memberA, http.MethodGet, "/api/phone/history", nil)
	if history.Code != http.StatusOK {
		t.Fatalf("member history status=%d body=%s", history.Code, history.Body.String())
	}
	var body struct {
		Records []phone.CallRecord `json:"records"`
	}
	if err := json.Unmarshal(history.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Records) != 1 || body.Records[0].CallID != "call-a" {
		t.Fatalf("member history = %+v", body.Records)
	}

	foreignRecording := performPrincipalPhoneRequest(memberB, http.MethodGet, "/api/phone/recordings/call_a.mp3", nil)
	if foreignRecording.Code != http.StatusNotFound {
		t.Fatalf("foreign recording status=%d body=%s", foreignRecording.Code, foreignRecording.Body.String())
	}
	ownedRecording := performPrincipalPhoneRequest(memberA, http.MethodGet, "/api/phone/recordings/call_a.mp3", nil)
	if ownedRecording.Code != http.StatusOK || ownedRecording.Body.String() != "owned-audio" {
		t.Fatalf("owned recording status=%d body=%q", ownedRecording.Code, ownedRecording.Body.String())
	}
	adminRecording := performPrincipalPhoneRequest(admin, http.MethodGet, "/api/phone/recordings/call_a.mp3", nil)
	if adminRecording.Code != http.StatusNotFound {
		t.Fatalf("admin recording status=%d body=%s", adminRecording.Code, adminRecording.Body.String())
	}

	deleted := performPrincipalPhoneRequest(memberA, http.MethodPost, "/api/phone/history/delete", map[string]any{"ids": []uint64{1, 2}})
	if deleted.Code != http.StatusOK || !bytes.Contains(deleted.Body.Bytes(), []byte(`"deleted":1`)) {
		t.Fatalf("scoped delete status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	adminHistory := performPrincipalPhoneRequest(admin, http.MethodGet, "/api/phone/history", nil)
	if adminHistory.Code != http.StatusOK || !bytes.Contains(adminHistory.Body.Bytes(), []byte(`"records":[]`)) {
		t.Fatalf("admin history status=%d body=%s", adminHistory.Code, adminHistory.Body.String())
	}
	body = struct {
		Records []phone.CallRecord `json:"records"`
	}{}
	memberBHistory := performPrincipalPhoneRequest(memberB, http.MethodGet, "/api/phone/history", nil)
	if memberBHistory.Code != http.StatusOK {
		t.Fatalf("member B history status=%d body=%s", memberBHistory.Code, memberBHistory.Body.String())
	}
	if err := json.Unmarshal(memberBHistory.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Records) != 1 || body.Records[0].CallID != "call-b" {
		t.Fatalf("member B remaining history = %+v", body.Records)
	}
}

func newScopedPhoneServer(t *testing.T, store phone.RecordStore) (*Server, func()) {
	t.Helper()
	service, err := phone.NewService(phone.ServiceOptions{
		Gateway: &phoneRouteGatewayStub{}, Store: store, WebRTCUDPAddress: "127.0.0.1:0", RecoveryGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{phone: service, shutdownCh: make(chan struct{})}
	return server, func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := service.Close(ctx); err != nil {
			t.Errorf("close phone service: %v", err)
		}
	}
}

func phonePrincipalRouter(server *Server, principal identity.Principal) *gin.Engine {
	router := gin.New()
	router.Use(func(c *gin.Context) {
		installPrincipal(c, principal, identity.WebSession{})
		c.Next()
	})
	server.registerPhoneRoutes(router.Group("/api"))
	return router
}

func performPrincipalPhoneRequest(router http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(payload))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}
