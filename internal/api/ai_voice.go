package api

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/yibaiba/hideck/internal/aivoice"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/identity"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Server) registerAIVoiceIntegrations(api *gin.RouterGroup) {
	group := api.Group("/integrations/ai-voice")
	group.POST("/batches", s.importAIVoiceBatch)
	group.GET("/batches/:external", s.integrationAIVoiceBatch)
	group.POST("/stop-calling", s.suppressAIVoiceRecipient)
}

func (s *Server) registerAIVoiceRoutes(api *gin.RouterGroup) {
	group := api.Group("/admin/ai-voice", RequireRole(identity.RoleAdmin))
	group.GET("/batches", s.listAIVoiceBatches)
	group.POST("/batches", s.createAIVoiceBatch)
	group.GET("/batches/:id", s.getAIVoiceBatch)
	group.POST("/batches/:id/approve", s.approveAIVoiceBatch)
	group.POST("/batches/:id/generate", s.generateAIVoiceBatch)
	group.PUT("/batches/:id/script/:recipient", s.editAIVoiceScript)
	group.POST("/batches/:id/stop", s.stopAIVoiceBatch)
	group.POST("/batches/:id/reject/:recipient", s.rejectAIVoiceRecipient)
	group.GET("/batches/:id/audio/:recipient", s.previewAIVoice)
	group.PUT("/integrations/:enterprise", s.createAIVoiceIntegration)
}

func (s *Server) aiVoiceDatabase(c *gin.Context) *gorm.DB {
	if s.aiVoice == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "AI 语音外呼服务暂不可用"})
		return nil
	}
	return s.aiVoice.db.WithContext(c.Request.Context())
}

func decodeAIVoice(c *gin.Context, value any, limit int64) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil || decoder.Decode(new(any)) != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"message": aivoice.ErrInvalid.Error()})
		return false
	}
	return true
}

func (s *Server) createAIVoiceIntegration(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	var input aiVoiceCaller
	if !decodeAIVoice(c, &input, 4096) {
		return
	}
	if err := input.normalize(); err != nil {
		respondAIVoiceError(c, err)
		return
	}
	var enterprise identity.Enterprise
	if err := database.First(&enterprise, "id = ?", c.Param("enterprise")).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	raw := make([]byte, 32)
	rand.Read(raw)
	key := "skav_" + base64.RawURLEncoding.EncodeToString(raw)
	row := aivoice.Integration{EnterpriseID: enterprise.ID, Digest: aivoice.Digest([]byte(key)), Organization: input.Organization, Callback: input.Callback}
	if err := database.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "enterprise_id"}}, UpdateAll: true}).Create(&row).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, gin.H{"key": key})
}

type aiVoiceCaller struct {
	Organization string `json:"organization"`
	Callback     string `json:"callback"`
}

func (caller *aiVoiceCaller) normalize() error {
	caller.Organization = strings.TrimSpace(caller.Organization)
	var valid bool
	caller.Callback, valid = aivoice.Phone(caller.Callback)
	if !valid || caller.Organization == "" || !aivoice.Text(caller.Organization, 60) {
		return aivoice.ErrInvalid
	}
	return nil
}

func (s *Server) authenticateAIVoiceIntegration(c *gin.Context) (*gorm.DB, aivoice.Integration) {
	var row aivoice.Integration
	key := bearerToken(c.GetHeader("Authorization"))
	if len(key) != 48 || !strings.HasPrefix(key, "skav_") {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "AI 外呼导入密钥无效"})
		return nil, row
	}
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return nil, row
	}
	err := database.Table("ai_voice_integrations AS i").Select("i.*").
		Joins("JOIN enterprises e ON e.id = i.enterprise_id").
		Where("i.digest = ?", aivoice.Digest([]byte(key))).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "AI 外呼导入密钥无效"})
		return nil, row
	}
	if err != nil {
		respondAIVoiceError(c, err)
		return nil, row
	}
	return database, row
}

func (s *Server) importAIVoiceBatch(c *gin.Context) {
	database, integration := s.authenticateAIVoiceIntegration(c)
	if database == nil {
		return
	}
	var data aivoice.Input
	if !decodeAIVoice(c, &data, 512<<10) {
		return
	}
	batch, created, err := s.saveAIVoiceBatch(database, data, aivoice.Batch{
		EnterpriseID: integration.EnterpriseID, Organization: integration.Organization, Callback: integration.Callback,
	})
	if err != nil {
		respondAIVoiceError(c, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	c.JSON(status, gin.H{"batch_id": batch.ID, "external_id": batch.ExternalID, "batch_date": batch.EffectiveDate(),
		"accepted": len(data.Items), "existing": !created, "starts_at": batch.StartsAt})
}

func (s *Server) createAIVoiceBatch(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	var input struct {
		aivoice.Input
		aiVoiceCaller
		EnterpriseID      string `json:"enterprise_id"`
		Title             string `json:"title"`
		ContactAuthorized bool   `json:"contact_authorized"`
	}
	if !decodeAIVoice(c, &input, 512<<10) {
		return
	}
	input.EnterpriseID = strings.TrimSpace(input.EnterpriseID)
	input.Title = strings.TrimSpace(input.Title)
	if input.EnterpriseID == "" || !aivoice.Text(input.Title, 100) || input.normalize() != nil {
		respondAIVoiceError(c, aivoice.ErrInvalid)
		return
	}
	if strings.TrimSpace(input.BatchDate) == "" && (input.Title == "" || input.ContactAuthorized) {
		respondAIVoiceError(c, aivoice.ErrInvalidBatchDate)
		return
	}
	var enterprise identity.Enterprise
	if err := database.Take(&enterprise, "id = ?", input.EnterpriseID).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	actor, _ := CurrentPrincipal(c)
	if strings.TrimSpace(input.UserID) == "" {
		input.UserID = actor.UserID
	}
	batch, created, err := s.saveAIVoiceBatch(database, input.Input, aivoice.Batch{
		EnterpriseID: enterprise.ID, Title: input.Title, Organization: input.Organization, Callback: input.Callback,
		CreatedBy: actor.UserID, ContactAuthorized: input.ContactAuthorized,
	})
	if err != nil {
		respondAIVoiceError(c, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	batch.BatchDate = batch.EffectiveDate()
	c.JSON(status, gin.H{"batch": batch})
}

func (s *Server) saveAIVoiceBatch(database *gorm.DB, data aivoice.Input, batch aivoice.Batch) (aivoice.Batch, bool, error) {
	if err := data.Normalize(batch.ContactAuthorized); err != nil {
		return aivoice.Batch{}, false, err
	}
	if data.UserID != "" {
		var user identity.User
		query := database.Where("id = ? AND disabled_at IS NULL", data.UserID)
		if data.UserID != batch.CreatedBy {
			query = query.Where("enterprise_id = ?", batch.EnterpriseID)
		}
		if err := query.Take(&user).Error; err != nil {
			return aivoice.Batch{}, false, err
		}
		batch.UserID, batch.Username = user.ID, user.Username
	}
	// Keep fingerprints identical for third-party retries made before this release.
	var fingerprintInput any = data
	if batch.CreatedBy != "" || batch.Title != "" {
		fingerprintInput = struct {
			aivoice.Input
			Title             string
			Organization      string
			Callback          string
			ContactAuthorized bool `json:",omitempty"`
		}{data, batch.Title, batch.Organization, batch.Callback, batch.ContactAuthorized}
	}
	encoded, err := json.Marshal(fingerprintInput)
	if err != nil {
		return aivoice.Batch{}, false, err
	}
	batch.ID, batch.ExternalID, batch.Fingerprint = uuid.NewString(), data.ExternalID, aivoice.Digest(encoded)
	batch.BatchDate = data.BatchDate
	batch.StartsAt = data.StartsAt
	created := true
	err = database.Transaction(func(tx *gorm.DB) error {
		result := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "enterprise_id"}, {Name: "external_id"}}, DoNothing: true}).Create(&batch)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			created = false
			var previous aivoice.Batch
			if err := tx.Take(&previous, "enterprise_id = ? AND external_id = ?", batch.EnterpriseID, batch.ExternalID).Error; err != nil {
				return err
			}
			if previous.Fingerprint != batch.Fingerprint {
				return aivoice.ErrConflict
			}
			batch = previous
			return nil
		}

		recipients := make([]aivoice.Recipient, 0, len(data.Items))
		status := aivoice.Preparing
		if batch.CreatedBy != "" {
			status = aivoice.Draft
		}
		for _, item := range data.Items {
			id := uuid.NewString()
			private, err := aivoice.SealPrivate(s.aiVoice.encryption, item, id)
			if err != nil {
				return err
			}
			recipients = append(recipients, aivoice.Recipient{ID: id, BatchID: batch.ID, Phone: item.Phone,
				ExternalID: item.ExternalID, Private: private, Scene: item.Scene, ConsentRef: item.ConsentRef,
				CourseName: item.CourseName, ClassStartsAt: item.ClassStartsAt,
				Status: status, NextRun: time.Now().UTC()})
		}
		return tx.CreateInBatches(recipients, 50).Error
	})
	return batch, created, err
}

func (s *Server) integrationAIVoiceBatch(c *gin.Context) {
	database, integration := s.authenticateAIVoiceIntegration(c)
	if database == nil {
		return
	}
	var batch aivoice.Batch
	if err := database.Take(&batch, "enterprise_id = ? AND external_id = ?", integration.EnterpriseID, c.Param("external")).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	var items []struct {
		ExternalID string `json:"external_id"`
		Status     string `json:"status"`
		Failure    string `json:"reason,omitempty"`
		Answered   bool   `json:"answered"`
		Attempts   int    `json:"attempts"`
	}
	if err := database.Model(&aivoice.Recipient{}).Select("external_id, status, failure, answered, attempts").Where("batch_id = ?", batch.ID).Order("external_id").Find(&items).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"batch_id": batch.ID, "external_id": batch.ExternalID, "batch_date": batch.EffectiveDate(), "user_id": batch.UserID,
		"items": items, "stopped": batch.StoppedAt != nil, "starts_at": batch.StartsAt})
}

func (s *Server) suppressAIVoiceRecipient(c *gin.Context) {
	database, integration := s.authenticateAIVoiceIntegration(c)
	if database == nil {
		return
	}
	var data struct {
		Phone string `json:"phone"`
	}
	if !decodeAIVoice(c, &data, 2048) {
		return
	}
	number, ok := aivoice.Phone(data.Phone)
	if !ok {
		respondAIVoiceError(c, aivoice.ErrInvalid)
		return
	}
	row := aivoice.Suppression{EnterpriseID: integration.EnterpriseID, Phone: number}
	var audioIDs []string
	err := database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
		batches := tx.Model(&aivoice.Batch{}).Select("id").Where("enterprise_id = ?", row.EnterpriseID)
		items := tx.Model(&aivoice.Recipient{}).Where("phone = ? AND batch_id IN (?) AND status IN ?", number, batches,
			[]string{aivoice.Draft, aivoice.Preparing, aivoice.Generating, aivoice.Review, aivoice.Queued})
		return cancelAIVoiceRecipients(items, &audioIDs, aivoice.Stopped, "opted_out")
	})
	if err != nil {
		respondAIVoiceError(c, err)
		return
	}
	s.aiVoice.removeAudio(audioIDs)
	c.Status(http.StatusNoContent)
}

func (s *Server) listAIVoiceBatches(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	var rows []aivoice.Batch
	if err := database.Order("created_at DESC, id ASC").Limit(100).Find(&rows).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	for i := range rows {
		rows[i].BatchDate = rows[i].EffectiveDate()
	}
	c.JSON(http.StatusOK, gin.H{"batches": rows, "ai_available": s.aiVoice.model.Available()})
}

func (s *Server) getAIVoiceBatch(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	var batch aivoice.Batch
	if err := database.Take(&batch, "id = ?", c.Param("id")).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	type entry struct {
		aivoice.Recipient
		MaskedPhone string `json:"masked_phone"`
		ScriptBody  string `json:"script_body,omitempty"`
	}
	var rows []aivoice.Recipient
	if err := database.Where("batch_id = ?", batch.ID).Order("external_id").Find(&rows).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	result := make([]entry, 0, len(rows))
	for _, row := range rows {
		tail := row.Phone[max(0, len(row.Phone)-4):]
		result = append(result, entry{row, "•••• " + tail, batch.ScriptBody(row.Script)})
	}
	batch.BatchDate = batch.EffectiveDate()
	c.JSON(http.StatusOK, gin.H{"batch": batch, "items": result})
}

func (s *Server) generateAIVoiceBatch(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	batch := database.Model(&aivoice.Batch{}).Select("id").
		Where("id = ? AND approved_at IS NULL AND stopped_at IS NULL", c.Param("id"))
	result := database.Model(&aivoice.Recipient{}).Where("batch_id IN (?)", batch).
		Where("status = ? OR (status = ? AND failure IN ?)", aivoice.Draft, aivoice.Failed, []string{"generation_failed", "synthesis_failed"}).
		Updates(map[string]any{"status": aivoice.Preparing, "failure": "", "next_run": time.Now().UTC()})
	if result.Error != nil {
		respondAIVoiceError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		c.JSON(http.StatusConflict, gin.H{"message": "该批次没有待生成的话术"})
		return
	}
	c.Status(http.StatusAccepted)
}

func (s *Server) editAIVoiceScript(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	var input struct {
		Text string `json:"text"`
	}
	if !decodeAIVoice(c, &input, 4096) {
		return
	}
	input.Text = strings.Join(strings.Fields(input.Text), " ")
	if input.Text == "" || !aivoice.Text(input.Text, 180) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请输入 1 到 180 字的播报正文"})
		return
	}
	id := c.Param("id")
	var batch aivoice.Batch
	if err := database.Take(&batch, "id = ?", id).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	editableBatch := database.Model(&aivoice.Batch{}).Select("id").Where("id = ? AND approved_at IS NULL AND stopped_at IS NULL", id)
	result := database.Model(&aivoice.Recipient{}).Where("id = ? AND batch_id IN (?)", c.Param("recipient"), editableBatch).
		Where("status IN ? OR (status = ? AND failure IN ?)", []string{aivoice.Draft, aivoice.Review},
			aivoice.Failed, []string{"generation_failed", "synthesis_failed", "script_rejected"}).
		Updates(map[string]any{"status": aivoice.Preparing, "failure": "", "script": batch.WrapScript(input.Text), "next_run": time.Now().UTC()})
	if result.Error != nil {
		respondAIVoiceError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		c.JSON(http.StatusConflict, gin.H{"message": "话术正在生成，或批次已批准、已停止，无法修改"})
		return
	}
	c.Status(http.StatusAccepted)
}

func (s *Server) approveAIVoiceBatch(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	actor, ok := CurrentPrincipal(c)
	if !ok {
		c.Status(http.StatusForbidden)
		return
	}
	var plan aivoice.Schedule
	if !decodeAIVoice(c, &plan, 4096) {
		return
	}
	startsAt, err := plan.StartTime(time.Now())
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	id := c.Param("id")
	err = database.Transaction(func(tx *gorm.DB) error {
		var pending int64
		if err := tx.Model(&aivoice.Recipient{}).Where("batch_id = ? AND status IN ?", id, []string{aivoice.Draft, aivoice.Preparing, aivoice.Generating}).Count(&pending).Error; err != nil {
			return err
		}
		if pending > 0 {
			return errAIVoicePending
		}
		now := time.Now().UTC()
		result := tx.Model(&aivoice.Recipient{}).Where("batch_id = ? AND status = ?", id, aivoice.Review).
			Updates(map[string]any{"status": aivoice.Queued, "next_run": startsAt})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return errAIVoicePending
		}
		result = tx.Model(&aivoice.Batch{}).Where("id = ? AND approved_at IS NULL AND stopped_at IS NULL", id).Updates(map[string]any{
			"approved_by": actor.UserID, "approved_at": now, "starts_at": startsAt})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errAIVoicePending
		}
		return nil
	})
	if err != nil {
		respondAIVoiceError(c, err)
		return
	}
	c.Status(http.StatusAccepted)
}

func (s *Server) stopAIVoiceBatch(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	var audioIDs []string
	err := database.Transaction(func(tx *gorm.DB) error {
		id := c.Param("id")
		result := tx.Model(&aivoice.Batch{}).Where("id = ?", id).Update("stopped_at", gorm.Expr("COALESCE(stopped_at, ?)", time.Now().UTC()))
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		items := tx.Model(&aivoice.Recipient{}).Where("batch_id = ? AND status IN ?", id, []string{aivoice.Draft, aivoice.Preparing, aivoice.Generating, aivoice.Review, aivoice.Queued})
		return cancelAIVoiceRecipients(items, &audioIDs, aivoice.Canceled, "batch_stopped")
	})
	if err != nil {
		respondAIVoiceError(c, err)
		return
	}
	s.aiVoice.removeAudio(audioIDs)
	c.Status(http.StatusNoContent)
}

func cancelAIVoiceRecipients(items *gorm.DB, audioIDs *[]string, state, reason string) error {
	if err := items.Session(&gorm.Session{}).Pluck("id", audioIDs).Error; err != nil {
		return err
	}
	return items.Updates(map[string]any{"status": state, "failure": reason}).Error
}

func (w *aiVoiceWorker) removeAudio(ids []string) {
	for _, id := range ids {
		_ = os.Remove(aivoice.AudioPath(w.directory, id))
	}
}

func (s *Server) previewAIVoice(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	var row aivoice.Recipient
	if err := database.Take(&row, "id = ? AND batch_id = ? AND status IN ?", c.Param("recipient"), c.Param("id"), []string{aivoice.Review, aivoice.Queued}).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	pcm, err := os.ReadFile(aivoice.AudioPath(s.aiVoice.directory, row.ID))
	if err != nil {
		respondAIVoiceError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.Data(http.StatusOK, "audio/wav", aivoice.WAV(pcm, callquality.OutreachSampleRate))
}

func (s *Server) rejectAIVoiceRecipient(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	id := c.Param("recipient")
	result := database.Model(&aivoice.Recipient{}).Where("id = ? AND batch_id = ? AND status = ?", id, c.Param("id"), aivoice.Review).
		Updates(map[string]any{"status": aivoice.Canceled, "failure": "review_rejected"})
	if result.Error != nil {
		respondAIVoiceError(c, result.Error)
		return
	}
	if result.RowsAffected != 1 {
		respondAIVoiceError(c, errAIVoicePending)
		return
	}
	_ = os.Remove(aivoice.AudioPath(s.aiVoice.directory, id))
	c.Status(http.StatusNoContent)
}

var errAIVoicePending = errors.New("没有可审批的话术，或批次仍在生成、已开始或已停止")

func respondAIVoiceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, aivoice.ErrInvalid), errors.Is(err, aivoice.ErrInvalidClassReminder), errors.Is(err, aivoice.ErrInvalidBatchDate):
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
	case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, os.ErrNotExist):
		c.JSON(http.StatusNotFound, gin.H{"message": "未找到批次或记录"})
	case errors.Is(err, aivoice.ErrConflict), errors.Is(err, errAIVoicePending):
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"message": "AI 外呼操作失败"})
	}
}
