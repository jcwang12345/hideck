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
	"github.com/yibaiba/hideck/internal/aivoice"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
)

type testVoiceScriptModel struct {
	drafted   string
	audioText string
}

func (m *testVoiceScriptModel) Available() bool { return true }
func (m *testVoiceScriptModel) DraftOutreach(_ context.Context, scene string) (string, error) {
	m.drafted = scene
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
	send(http.MethodPost, path, body, first, 202)
	send(http.MethodPost, path, body, first, 200)
	send(http.MethodPost, path, strings.Replace(body, "12025550120", "12025550121", 1), first, 409)
	send(http.MethodGet, path+"/batch-a", "", second, 404)
	current, batch, err := worker.claimPreparation(t.Context())
	if err != nil || current.ID == "" || current.Status != aivoice.Generating || len(current.Private) == 0 || strings.Contains(string(current.Private), "仅本地") {
		t.Fatalf("prepare claim was not protected: %v", err)
	}
	worker.prepare(t.Context(), current, batch)
	if model.drafted != "general follow-up reminder" || strings.Contains(model.audioText, "仅本地") || !strings.Contains(model.audioText, "自动语音") {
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
	if claimed, _, err := worker.claimDial(t.Context(), time.Now()); err != nil || claimed.ID != "" {
		t.Fatalf("unapproved batch was eligible: %+v, %v", claimed, err)
	}
	catalog := env.server.resourceCatalog
	pool, err := catalog.CreateNumberPool(t.Context(), env.admin.ID, resourcecatalog.CreateNumberPoolInput{Name: "AI voice test"})
	if err != nil {
		t.Fatal(err)
	}
	number, err := catalog.UpsertPhoneNumber(t.Context(), env.admin.ID, resourcecatalog.PhoneNumberInput{E164: "+12025550142"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.ReplacePoolMembers(t.Context(), env.admin.ID, pool.ID, []resourcecatalog.PoolMemberInput{{PhoneNumberID: number.ID}}); err != nil {
		t.Fatal(err)
	}
	approval, err := json.Marshal(aivoice.Schedule{PoolID: pool.ID, TimeZone: "UTC", From: "09:00", Until: "18:00", Parallelism: 1})
	if err != nil {
		t.Fatal(err)
	}
	approvePath := "/admin/ai-voice/batches/" + batch.ID + "/approve"
	send(http.MethodPost, approvePath, string(approval), "", 202)
	send(http.MethodPost, approvePath, string(approval), "", 409)
	send(http.MethodPost, "/integrations/ai-voice/stop-calling", `{"phone":"+12025550120"}`, second, 204)
	nextNoon := time.Now().UTC().Add(24 * time.Hour).Truncate(24 * time.Hour).Add(12 * time.Hour)
	if found, _, err := worker.claimDial(t.Context(), nextNoon.Add(8*time.Hour)); err != nil || found.ID != "" {
		t.Fatalf("out-of-window dial: %+v %v", found, err)
	}
	found, _, err := worker.claimDial(t.Context(), nextNoon)
	if err != nil || found.ID != current.ID {
		t.Fatalf("tenant-scoped stop-calling should not affect the other batch: %+v %v", found, err)
	}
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
	if state, reason := classifyAIVoice(phone.PromptResult{Answered: true}, nil); state != aivoice.Failed || reason != "hung_up_during_playback" {
		t.Fatal("interrupted playback should not be classified as complete")
	}
}
