package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/aivoice"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
)

type testVoiceScriptModel struct {
	drafted   callquality.OutreachDraft
	audioText string
}

func (m *testVoiceScriptModel) Available() bool { return true }
func (m *testVoiceScriptModel) DraftOutreach(_ context.Context, draft callquality.OutreachDraft) (string, error) {
	m.drafted = draft
	if draft.CourseName != "" {
		return draft.CourseName + "将于" + draft.ClassTime + "开始。", nil
	}
	return "您有一项服务提醒。", nil
}
func (m *testVoiceScriptModel) ApproveOutreach(_ context.Context, _ string) (bool, error) {
	return true, nil
}
func (m *testVoiceScriptModel) SynthOutreach(_ context.Context, text string) ([]byte, error) {
	m.audioText = text
	return make([]byte, callquality.OutreachSampleRate*2), nil
}

func TestAIVoiceConsentIdempotencyApprovalAndStopCalling(t *testing.T) {
	env := newResourceAPITest(t)
	database := env.db
	if err := database.AutoMigrate(&aivoice.Batch{}, &aivoice.Recipient{}, &aivoice.Integration{}, &aivoice.Suppression{}); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	key, err := aivoice.LocalEncryption(directory)
	if err != nil {
		t.Fatal(err)
	}
	model := &testVoiceScriptModel{}
	worker := &aiVoiceWorker{db: database, directory: directory, encryption: key, model: model}
	env.server.aiVoice = worker
	router := gin.New()
	api := router.Group("/api")
	env.server.registerAIVoiceIntegrations(api)
	secured := api.Group("", func(c *gin.Context) {
		installPrincipal(c, identity.Principal{UserID: env.admin.ID, Role: identity.RoleAdmin}, identity.WebSession{})
	})
	env.server.registerAIVoiceRoutes(secured)

	send := func(method, path, body, key string, want int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, "/api"+path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("Authorization", "Bearer "+key)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, response.Code, want, response.Body)
		}
		return response
	}
	newKey := func(enterprise string) string {
		t.Helper()
		row := identity.Enterprise{ID: enterprise, Name: enterprise, NameKey: enterprise}
		if err := database.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		response := send(http.MethodPut, "/admin/ai-voice/integrations/"+enterprise, `{"organization":"测试机构","callback":"+12025550124"}`, "", 201)
		var data struct{ Key string }
		if err := json.Unmarshal(response.Body.Bytes(), &data); err != nil || !strings.HasPrefix(data.Key, "skav_") {
			t.Fatalf("invalid key response: %v", err)
		}
		return data.Key
	}

	first, second := newKey("e-one"), newKey("e-two")
	const path = "/integrations/ai-voice/batches"
	const body = `{"external_id":"batch-a","items":[{"external_id":"test-a","phone":"+12025550120","name":"仅本地姓名","condition":"仅本地病情","scene":"follow_up","consent_ref":"consent-1"}]}`
	send(http.MethodPost, path, body, "", 401)
	send(http.MethodPost, path, strings.Replace(body, "consent-1", "", 1), first, 400)
	send(http.MethodPost, path, strings.Replace(body, `"items"`, `"user_id":"`+env.member.ID+`","items"`, 1), first, 404)
	send(http.MethodPost, path, body, first, 202)
	send(http.MethodPost, path, body, first, 200)
	send(http.MethodPost, path, strings.Replace(body, "12025550120", "12025550121", 1), first, 409)
	scheduledBody := strings.Replace(body, `"batch-a","items"`, `"batch-b","starts_at":"2030-12-10T09:00:00+08:00","items"`, 1)
	scheduled := send(http.MethodPost, path, scheduledBody, first, 202)
	require.Contains(t, scheduled.Body.String(), `"starts_at":"2030-12-10T01:00:00Z"`)
	send(http.MethodPost, path, strings.Replace(scheduledBody, "09:00:00+08:00", "01:00:00Z", 1), first, 200)
	send(http.MethodPost, path, strings.Replace(scheduledBody, "09:00:00+08:00", "10:00:00+08:00", 1), first, 409)
	detail := send(http.MethodGet, path+"/batch-b", "", first, 200)
	require.Contains(t, detail.Body.String(), `"starts_at":"2030-12-10T01:00:00Z"`)
	require.NoError(t, database.Where("external_id = ?", "batch-b").Delete(&aivoice.Batch{}).Error)
	require.NoError(t, database.Where("batch_id NOT IN (SELECT id FROM ai_voice_batches)").Delete(&aivoice.Recipient{}).Error)
	send(http.MethodGet, path+"/batch-a", "", second, 404)
	current, batch, err := worker.claimPreparation(t.Context())
	if err != nil || current.ID == "" || current.Status != aivoice.Generating || len(current.Private) == 0 || strings.Contains(string(current.Private), "仅本地") {
		t.Fatalf("prepare claim was not protected: %v", err)
	}
	worker.prepare(t.Context(), current, batch)
	if model.drafted != (callquality.OutreachDraft{Scene: "general follow-up reminder"}) ||
		strings.Contains(model.audioText, "仅本地") || !strings.Contains(model.audioText, "自动语音") {
		t.Fatal("outreach model payload was not limited to public speech")
	}
	var items []aivoice.Recipient
	if err := database.Find(&items).Error; err != nil || len(items) != 1 || items[0].Status != aivoice.Review {
		t.Fatalf("unexpected prepared rows: %d, %v", len(items), err)
	}
	preview := send(http.MethodGet, "/admin/ai-voice/batches/"+batch.ID+"/audio/"+current.ID, "", "", 200)
	if !strings.HasPrefix(preview.Body.String(), "RIFF") {
		t.Fatal("preview is not valid WAV")
	}
	claimed, err := worker.claimDial(t.Context(), time.Now(), current.ID)
	require.NoError(t, err)
	require.False(t, claimed, "unapproved batch was eligible")
	start := time.Now().UTC().Add(time.Hour)
	approval, err := json.Marshal(aivoice.Schedule{StartsAt: &start})
	require.NoError(t, err)
	approvePath := "/admin/ai-voice/batches/" + batch.ID + "/approve"
	send(http.MethodPost, approvePath, `{"pool_id":"legacy","starts_at":"2099-12-10T09:00:00+08:00"}`, "", 400)
	send(http.MethodPost, approvePath, string(approval), "", 202)
	send(http.MethodPost, approvePath, string(approval), "", 409)
	send(http.MethodPost, "/integrations/ai-voice/stop-calling", `{"phone":"+12025550120"}`, second, 204)
	due, err := worker.dueBatches(t.Context(), start.Add(-time.Second))
	require.NoError(t, err)
	require.Empty(t, due, "batch scheduled in the future")
	claimed, err = worker.claimDial(t.Context(), start, current.ID)
	require.NoError(t, err)
	require.True(t, claimed, "tenant-scoped stop-calling should not affect the other batch")
	if err := database.Model(&current).Update("status", aivoice.Queued).Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, "/integrations/ai-voice/stop-calling", `{"phone":"+12025550120"}`, first, 204)
	if _, err := os.Stat(aivoice.AudioPath(directory, current.ID)); !os.IsNotExist(err) {
		t.Fatalf("canceled audio was not removed: %v", err)
	}
	result := send(http.MethodGet, path+"/batch-a", "", first, 200)
	if !strings.Contains(result.Body.String(), "opted_out") || strings.Contains(result.Body.String(), "12025550120") || strings.Contains(result.Body.String(), "仅本地") {
		t.Fatalf("incorrect or unsafe integration status: %s", result.Body)
	}
	require.NoError(t, database.Model(&env.member).Update("enterprise_id", "e-two").Error)
	ownedBatch := strings.Replace(body, `"items"`, `"user_id":"`+env.member.ID+`","items"`, 1)
	send(http.MethodPost, path, ownedBatch, second, 202)
	status := send(http.MethodGet, path+"/batch-a", "", second, 200)
	require.Contains(t, status.Body.String(), env.member.ID)
	var legacy aivoice.Batch
	require.NoError(t, database.Take(&legacy, "enterprise_id = ? AND external_id = ?", "e-two", "batch-a").Error)
	require.Contains(t, status.Body.String(), `"batch_date":"`+legacy.EffectiveDate()+`"`)

	dated := strings.Replace(ownedBatch, `"external_id":"batch-a"`, `"external_id":"batch-dated","batch_date":"2028-02-29"`, 1)
	send(http.MethodPost, path, strings.Replace(dated, "2028-02-29", "2027-02-29", 1), second, 400)
	send(http.MethodPost, path, strings.Replace(dated, "consent-1", "", 1), second, 400)
	require.Contains(t, send(http.MethodPost, path, dated, second, 202).Body.String(), `"batch_date":"2028-02-29"`)
	send(http.MethodPost, path, dated, second, 200)
	send(http.MethodPost, path, strings.Replace(dated, "2028-02-29", "2028-03-01", 1), second, 409)
	require.Contains(t, send(http.MethodGet, path+"/batch-dated", "", second, 200).Body.String(), `"batch_date":"2028-02-29"`)
	if state, reason := classifyAIVoice(phone.PromptResult{Answered: true}, nil); state != aivoice.Failed || reason != "hung_up_during_playback" {
		t.Fatal("interrupted playback should not be classified as complete")
	}
}

func TestManualAIVoiceBatchUsesAdminSessionAndSharedReview(t *testing.T) {
	env := newResourceAPITest(t)
	require.NoError(t, env.db.AutoMigrate(&aivoice.Batch{}, &aivoice.Recipient{}, &aivoice.Integration{}, &aivoice.Suppression{}))
	enterprise, err := env.server.identityService.SaveEnterprise(t.Context(), "", "示例企业")
	require.NoError(t, err)
	directory := t.TempDir()
	key, err := aivoice.LocalEncryption(directory)
	require.NoError(t, err)
	model := &testVoiceScriptModel{}
	worker := &aiVoiceWorker{db: env.db, directory: directory, encryption: key, model: model}
	env.server.aiVoice = worker
	router := gin.New()
	api := router.Group("/api", func(c *gin.Context) {
		switch c.GetHeader("X-Test-Principal") {
		case "admin":
			installPrincipal(c, identity.Principal{UserID: env.admin.ID, Role: identity.RoleAdmin}, identity.WebSession{})
		case "member":
			installPrincipal(c, identity.Principal{UserID: env.member.ID, Role: identity.RoleMember}, identity.WebSession{})
		}
	})
	env.server.registerAIVoiceRoutes(api)
	send := func(method, path, role, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Test-Principal", role)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		require.Equal(t, status, res.Code, "%s", res.Body)
		return res
	}
	const path = "/api/admin/ai-voice/batches"
	body := `{"enterprise_id":"` + enterprise.ID + `","external_id":"manual-test","title":"课程通知","organization":"示例企业","callback":"+12025550124","items":[{"external_id":"customer-1","phone":"+12025550120","name":"示例姓名","condition":"本地备注","scene":"class_reminder","course_name":"基础数学","class_starts_at":"2027-02-03T19:30:00+08:00","consent_ref":"reference-1"}]}`
	send(http.MethodPost, path, "", body, http.StatusUnauthorized)
	send(http.MethodPost, path, "member", body, http.StatusForbidden)
	send(http.MethodPost, path, "admin", strings.Replace(body, "reference-1", "", 1), http.StatusBadRequest)
	send(http.MethodPost, path, "admin", strings.Replace(body, `"course_name":"基础数学",`, "", 1), http.StatusBadRequest)
	send(http.MethodPost, path, "admin", strings.Replace(body, `"class_starts_at":"2027-02-03T19:30:00+08:00",`, "", 1), http.StatusBadRequest)
	created := send(http.MethodPost, path, "admin", body, http.StatusCreated)
	repeated := send(http.MethodPost, path, "admin", body, http.StatusOK)
	send(http.MethodPost, path, "admin", strings.Replace(body, "19:30", "19:45", 1), http.StatusConflict)
	require.Equal(t, created.Body.String(), repeated.Body.String())
	var result struct{ Batch aivoice.Batch }
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &result))
	require.Equal(t, "课程通知", result.Batch.Title)
	require.Equal(t, env.admin.ID, result.Batch.UserID)
	require.Equal(t, env.admin.Username, result.Batch.Username)
	require.Nil(t, result.Batch.ApprovedAt)
	var integrations int64
	require.NoError(t, env.db.Model(&aivoice.Integration{}).Count(&integrations).Error)
	require.Zero(t, integrations)
	draft, _, err := worker.claimPreparation(t.Context())
	require.NoError(t, err)
	require.Empty(t, draft.ID)
	batchPath := path + "/" + result.Batch.ID
	send(http.MethodPost, batchPath+"/generate", "admin", "", http.StatusAccepted)
	item, claimedBatch, err := worker.claimPreparation(t.Context())
	require.NoError(t, err)
	require.Equal(t, result.Batch.ID, claimedBatch.ID)
	require.Equal(t, "reference-1", item.ConsentRef)
	require.NotContains(t, string(item.Private), "本地备注")
	worker.prepare(t.Context(), item, claimedBatch)
	require.Equal(t, callquality.OutreachDraft{
		Scene: "class reminder", CourseName: "基础数学", ClassTime: "北京时间2027年2月3日19点30分",
	}, model.drafted)
	detail := send(http.MethodGet, batchPath, "admin", "", http.StatusOK)
	require.Contains(t, detail.Body.String(), `"status":"review"`)
	require.Contains(t, detail.Body.String(), `"course_name":"基础数学"`)
	require.Contains(t, detail.Body.String(), "基础数学将于北京时间2027年2月3日19点30分开始")
	require.NotContains(t, detail.Body.String(), "本地备注")
	claimed, err := worker.claimDial(t.Context(), time.Now(), item.ID)
	require.NoError(t, err)
	require.False(t, claimed)

	editPath := batchPath + "/script/" + item.ID
	send(http.MethodPut, editPath, "admin", `{"text":"请查收您的服务提醒。"}`, http.StatusAccepted)
	send(http.MethodGet, batchPath+"/audio/"+item.ID, "admin", "", http.StatusNotFound)
	edited, batch, err := worker.claimPreparation(t.Context())
	require.NoError(t, err)
	require.Equal(t, item.ID, edited.ID)
	model.drafted = callquality.OutreachDraft{}
	worker.prepare(t.Context(), edited, batch)
	require.Empty(t, model.drafted)
	require.Equal(t, batch.WrapScript("请查收您的服务提醒。"), model.audioText)
	detail = send(http.MethodGet, batchPath, "admin", "", http.StatusOK)
	require.Contains(t, detail.Body.String(), `"script_body":"请查收您的服务提醒。"`)
	send(http.MethodGet, batchPath+"/audio/"+item.ID, "admin", "", http.StatusOK)

	zone := time.FixedZone("Beijing", 8*60*60)
	tomorrow := time.Now().In(zone).AddDate(0, 0, 1)
	start := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 23, 0, 0, 0, zone)
	approval, err := json.Marshal(aivoice.Schedule{StartsAt: &start})
	require.NoError(t, err)
	send(http.MethodPost, batchPath+"/approve", "admin", string(approval), http.StatusAccepted)
	send(http.MethodPut, editPath, "admin", `{"text":"审批后修改。"}`, http.StatusConflict)
	claimed, err = worker.claimDial(t.Context(), start.Add(-time.Minute), item.ID)
	require.NoError(t, err)
	require.False(t, claimed)
	scheduled, err := worker.dueBatches(t.Context(), start)
	require.NoError(t, err)
	require.Len(t, scheduled, 1)
	require.NotNil(t, scheduled[0].StartsAt)
	require.True(t, scheduled[0].StartsAt.Equal(start))
	claimed, err = worker.claimDial(t.Context(), start, item.ID)
	require.NoError(t, err)
	require.True(t, claimed)

	dated := strings.NewReplacer(
		`"external_id":"manual-test","title":"课程通知"`, `"external_id":"manual-dated","batch_date":"2027-02-03","contact_authorized":true`,
		`,"consent_ref":"reference-1"`, "",
		`"condition":"本地备注"`, `"condition":"本地备注","health_condition":"恢复期间容易疲劳"`,
	).Replace(body)
	send(http.MethodPost, path, "admin", strings.Replace(dated, `,"batch_date":"2027-02-03"`, "", 1), http.StatusBadRequest)
	send(http.MethodPost, path, "admin", strings.Replace(dated, `"contact_authorized":true`, `"contact_authorized":false`, 1), http.StatusBadRequest)
	newBatch := send(http.MethodPost, path, "admin", dated, http.StatusCreated)
	var datedResult struct{ Batch aivoice.Batch }
	require.NoError(t, json.Unmarshal(newBatch.Body.Bytes(), &datedResult))
	require.Equal(t, "2027-02-03", datedResult.Batch.BatchDate)
	require.Empty(t, datedResult.Batch.Title)
	require.True(t, datedResult.Batch.ContactAuthorized)
	require.Equal(t, env.admin.ID, datedResult.Batch.CreatedBy)
	require.Nil(t, datedResult.Batch.ApprovedAt)
	send(http.MethodPost, path, "admin", dated, http.StatusOK)
	datedPath := path + "/" + datedResult.Batch.ID
	var datedRecipient aivoice.Recipient
	require.NoError(t, env.db.Take(&datedRecipient, "batch_id = ?", datedResult.Batch.ID).Error)
	require.Equal(t, aivoice.Draft, datedRecipient.Status)
	require.Empty(t, datedRecipient.ConsentRef)
	require.Zero(t, datedRecipient.Attempts)
	require.NotContains(t, string(datedRecipient.Private), "恢复期间容易疲劳")
	send(http.MethodPost, datedPath+"/generate", "admin", "", http.StatusAccepted)
	datedRecipient, datedBatch, err := worker.claimPreparation(t.Context())
	require.NoError(t, err)
	require.Equal(t, datedResult.Batch.ID, datedBatch.ID)
	worker.prepare(t.Context(), datedRecipient, datedBatch)
	require.Equal(t, callquality.OutreachDraft{
		Scene: "class reminder", CourseName: "基础数学", ClassTime: "北京时间2027年2月3日19点30分",
		HealthCondition: "恢复期间容易疲劳",
	}, model.drafted)
	detail = send(http.MethodGet, datedPath, "admin", "", http.StatusOK)
	require.Contains(t, detail.Body.String(), `"status":"review"`)
	require.NotContains(t, detail.Body.String(), "恢复期间容易疲劳")
	require.NotContains(t, model.audioText, "恢复期间容易疲劳")
}

func TestAIVoiceUsesIdleDomesticLinesAndRecordsUnansweredCallsOnce(t *testing.T) {
	env := newResourceAPITest(t)
	database := env.db
	require.NoError(t, database.AutoMigrate(&aivoice.Batch{}, &aivoice.Recipient{}, &aivoice.Suppression{}))
	worker := &aiVoiceWorker{db: database, directory: t.TempDir()}
	now := time.Now().UTC()
	batch := aivoice.Batch{
		ID: "batch", EnterpriseID: "enterprise", ExternalID: "task", StartsAt: &now,
		ApprovedAt: &now, ApprovedBy: env.admin.ID, ContactAuthorized: true,
	}
	require.NoError(t, database.Create(&batch).Error)
	recipients := []aivoice.Recipient{
		{ID: "a", Phone: "+12025550120"},
		{ID: "b", Phone: "+12025550121"},
		{ID: "c", Phone: "+12025550122"},
		{ID: "d", Phone: "+12025550123"},
		{ID: "e", Phone: "+442079460958"},
		{ID: "f", Phone: "+601174307571"},
	}
	for index := range recipients {
		item := &recipients[index]
		item.BatchID, item.Status, item.NextRun = batch.ID, aivoice.Queued, now
		require.NoError(t, aivoice.WriteAudio(worker.directory, item.ID, make([]byte, 32)))
	}
	require.NoError(t, database.Create(&recipients).Error)

	line := func(id, number string) aiVoiceLine {
		return aiVoiceLine{
			candidate: dispatch.Candidate{DeviceID: id, NumberID: id},
			resource:  resourcecatalog.CurrentVoiceResource{Number: resourcecatalog.PhoneNumber{ID: id, E164: number}},
			country:   callerRegion(number),
		}
	}
	lines := []aiVoiceLine{
		line("gb", "+442079460950"),
		line("busy-us", "+12025550131"),
		line("us-1", "+12025550132"),
		line("us-2", "+12025550133"),
		line("us-3", "+12025550134"),
	}
	busy := map[string]bool{"busy-us": true}
	started := map[string]string{}
	launch := func(item aivoice.Recipient, _ aivoice.Batch, line aiVoiceLine) {
		require.False(t, busy[line.candidate.DeviceID], "device used twice")
		require.NotContains(t, started, item.ID, "recipient dialed twice")
		busy[line.candidate.DeviceID] = true
		started[item.ID] = line.candidate.DeviceID
	}
	isBusy := func(line aiVoiceLine) bool { return busy[line.candidate.DeviceID] }
	ctx := t.Context()
	require.NoError(t, worker.dispatchAIVoiceBatches(ctx, env.server.resourceCatalog, []aivoice.Batch{batch}, lines, now, isBusy, launch))
	require.Equal(t, map[string]string{"a": "us-1", "b": "us-2", "c": "us-3", "e": "gb"}, started)
	for _, id := range []string{"d", "f"} {
		var waiting aivoice.Recipient
		require.NoError(t, database.Take(&waiting, "id = ?", id).Error)
		require.Equal(t, aivoice.Queued, waiting.Status)
		require.Equal(t, "line_wait", waiting.Failure)
		require.Zero(t, waiting.Attempts)
	}

	for index, outcome := range []string{"busy", "no_answer"} {
		item := recipients[index]
		err := worker.dial(ctx, item, batch, func(context.Context, []int16) (phone.PromptResult, error) {
			return phone.PromptResult{CallID: item.ID + "-call", Outcome: outcome}, nil
		})
		require.NoError(t, err)
		delete(busy, started[item.ID])
		var saved aivoice.Recipient
		require.NoError(t, database.Take(&saved, "id = ?", item.ID).Error)
		require.Equal(t, aivoice.Failed, saved.Status)
		require.Equal(t, outcome, saved.Failure)
		require.Equal(t, 1, saved.Attempts)
		require.Equal(t, item.ID+"-call", saved.CallID)
	}
	require.NoError(t, worker.dispatchAIVoiceBatches(ctx, env.server.resourceCatalog, []aivoice.Batch{batch}, lines, now.Add(time.Hour), isBusy, launch))
	require.Equal(t, "us-1", started["d"])
	require.NotContains(t, started, "f")
}
