package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
)

func TestMarketingSMSSettingsApplyAndReschedule(t *testing.T) {
	previous := db.DB
	require.NoError(t, db.Init(filepath.Join(t.TempDir(), "marketing-sms.db")))
	database := db.DB
	t.Cleanup(func() {
		connection, err := database.DB()
		if err == nil {
			_ = connection.Close()
		}
		db.DB = previous
	})
	pool := device.NewPool(&config.Config{})
	t.Cleanup(func() { _ = pool.Shutdown() })
	worker := &device.Worker{ID: "marketing-test-device", Backend: &smsIdentityBackendStub{imsi: "test-imsi"}}
	pool.AttachWorkerWithSMSIdentityForTest(worker, device.SMSIdentity{ICCID: "test-card", IMSI: "test-imsi"})
	s := &Server{pool: pool}
	admin := identity.Principal{UserID: "marketing-test-admin", Role: identity.RoleAdmin}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		principal := admin
		if c.GetHeader("Test-Member") == "yes" {
			principal.Role = identity.RoleMember
		}
		c.Set(principalGinKey, principal)
	})
	router.GET("/window", RequireRole(identity.RoleAdmin), s.handleGetMarketingSMSWindow)
	router.PUT("/window", RequireRole(identity.RoleAdmin), s.handleUpdateMarketingSMSWindow)
	router.PUT("/recipient", RequireRole(identity.RoleAdmin), s.handleSaveMarketingSMSRecipient)
	router.POST("/sms/send", s.handleSendSMS)

	send := func(method, path, body string, member bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		if member {
			req.Header.Set("Test-Member", "yes")
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	get := send(http.MethodGet, "/window", "", false)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	require.JSONEq(t, `{"start":"09:00","end":"20:00"}`, get.Body.String())
	require.Equal(t, http.StatusForbidden, send(http.MethodPut, "/window", `{"start":"10:15","end":"10:16"}`, true).Code)
	require.Equal(t, http.StatusBadRequest, send(http.MethodPut, "/window", `{"start":"07:59","end":"20:00"}`, false).Code)
	for _, item := range []struct {
		phone, zone, region string
	}{
		{"+12125550123", "America/New_York", "NY"},
		{"+12135550123", "America/Los_Angeles", "CA"},
	} {
		body, _ := json.Marshal(map[string]string{
			"phone": item.phone, "timezone": item.zone, "region": item.region, "region_start": "08:00",
			"region_end": "21:00", "consent_ref": "test-opt-in-and-list-check",
		})
		result := send(http.MethodPut, "/recipient", string(body), false)
		require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	}
	ctx := context.Background()
	phones := []string{"+12125550123", "+12135550123"}
	var jobs []db.MarketingSMSJob
	create := func(phone string) db.MarketingSMSJob {
		t.Helper()
		body, _ := json.Marshal(sendSMSRequest{DeviceID: worker.ID, Phone: phone, Message: "fixture", Purpose: "marketing"})
		response := send(http.MethodPost, "/sms/send", string(body), false)
		require.Equal(t, http.StatusAccepted, response.Code, response.Body.String())
		var result struct {
			Status string `json:"status"`
			ID     string `json:"queue_id"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
		require.Equal(t, "queued", result.Status)
		var job db.MarketingSMSJob
		require.NoError(t, database.Take(&job, "id = ?", result.ID).Error)
		return job
	}
	for _, phone := range phones {
		jobs = append(jobs, create(phone))
	}

	// Pick a narrow window that excludes the test's current hour in both locations.
	plans := []db.MarketingSMSWindow{{Start: "10:15", End: "10:16"}, {Start: "17:42", End: "17:43"}}
	for _, proposed := range plans {
		body, _ := json.Marshal(proposed)
		before := time.Now().UTC()
		result := send(http.MethodPut, "/window", string(body), false)
		after := time.Now().UTC()
		require.Equal(t, http.StatusOK, result.Code, result.Body.String())
		require.NotZero(t, jsonCount(t, result.Body.Bytes()))
		for _, original := range jobs {
			recipient, err := db.FindMarketingSMSRecipient(database, "platform", original.Phone)
			require.NoError(t, err)
			var saved db.MarketingSMSJob
			require.NoError(t, database.Take(&saved, "id = ?", original.ID).Error)
			minimum, err := proposed.Next(before, recipient)
			require.NoError(t, err)
			maximum, err := proposed.Next(after, recipient)
			require.NoError(t, err)
			require.False(t, saved.SendAt.Before(minimum) || saved.SendAt.After(maximum), "recalculated send_at=%v range=%v–%v", saved.SendAt, minimum, maximum)

			fresh := create(original.Phone)
			want, err := proposed.Next(fresh.CreatedAt, recipient)
			require.NoError(t, err)
			require.WithinDuration(t, want, fresh.SendAt, time.Second)
			t.Logf("%s %s/%s queued -> %s", recipient.Timezone, proposed.Start, proposed.End, saved.SendAt.Format(time.RFC3339))
		}
	}
	var audit int64
	require.NoError(t, database.Model(&resourcecatalog.AuditEvent{}).Where("action = ?", "marketing_sms.window_updated").Count(&audit).Error)
	require.EqualValues(t, len(plans), audit)

	require.NoError(t, db.SaveSMSForIdentity(db.SMSRecord{
		Identity: db.SMSIdentity{ICCID: "test-card", IMSI: "test-imsi"},
		Sender:   phones[0], Recipient: "+12025550123", Content: "STOP!", Type: 1, Timestamp: time.Now(),
	}))
	_, err := s.queueMarketingSMS(ctx, admin, phones[0], "another-card", marketingSMSRequest{Send: &sendSMSRequest{Phone: phones[0], Message: "fixture"}})
	require.ErrorIs(t, err, db.ErrSMSMarketingOptOut)
	var stopped int64
	require.NoError(t, database.Model(&db.MarketingSMSJob{}).Where("phone = ? AND state = ?", phones[0], "opted_out").Count(&stopped).Error)
	require.EqualValues(t, 3, stopped)
}

func jsonCount(t *testing.T, body []byte) int {
	t.Helper()
	var result struct {
		Rescheduled int `json:"rescheduled"`
	}
	require.NoError(t, json.Unmarshal(body, &result))
	return result.Rescheduled
}

func TestMarketingSMSLocalBoundariesAndDST(t *testing.T) {
	window := db.MarketingSMSWindow{Start: "09:00", End: "20:00"}
	recipient := db.MarketingSMSRecipient{Region: "NY", Timezone: "America/New_York", RegionStart: "08:00", RegionEnd: "21:00", ConsentRef: "fixture"}
	for _, tc := range []struct{ utc, next string }{
		{"2026-03-07T13:59:59Z", "2026-03-07T14:00:00Z"},
		{"2026-03-07T14:00:00Z", "2026-03-07T14:00:00Z"},
		{"2026-03-08T00:59:59Z", "2026-03-08T00:59:59Z"},
		{"2026-03-08T01:00:00Z", "2026-03-08T13:00:00Z"},
		{"2026-11-01T00:00:00Z", "2026-11-01T14:00:00Z"},
	} {
		now, err := time.Parse(time.RFC3339, tc.utc)
		require.NoError(t, err)
		next, err := window.Next(now, recipient)
		require.NoError(t, err)
		require.Equal(t, tc.next, next.Format(time.RFC3339))
	}
}
