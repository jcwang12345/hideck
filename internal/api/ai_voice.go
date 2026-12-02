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
	group.GET("/batches/:id", s.getAIVoiceBatch)
	group.POST("/batches/:id/approve", s.approveAIVoiceBatch)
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
	var input struct {
		Organization string `json:"organization"`
		Callback     string `json:"callback"`
	}
	if !decodeAIVoice(c, &input, 4096) {
		return
	}
	input.Organization = strings.TrimSpace(input.Organization)
	callback, ok := aivoice.Phone(input.Callback)
	if !ok || input.Organization == "" || !aivoice.Text(input.Organization, 60) {
		respondAIVoiceError(c, aivoice.ErrInvalid)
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
	row := aivoice.Integration{EnterpriseID: enterprise.ID, Digest: aivoice.Digest([]byte(key)), Organization: input.Organization, Callback: callback}
	if err := database.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "enterprise_id"}}, UpdateAll: true}).Create(&row).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, gin.H{"key": key})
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
	if err := data.Normalize(); err != nil {
		respondAIVoiceError(c, err)
		return
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		respondAIVoiceError(c, err)
		return
	}
	batch := aivoice.Batch{ID: uuid.NewString(), EnterpriseID: integration.EnterpriseID, ExternalID: data.ExternalID,
		Organization: integration.Organization, Callback: integration.Callback, Fingerprint: aivoice.Digest(encoded)}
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
		for _, item := range data.Items {
			id := uuid.NewString()
			private, err := aivoice.SealPrivate(s.aiVoice.encryption, item, id)
			if err != nil {
				return err
			}
			recipients = append(recipients, aivoice.Recipient{ID: id, BatchID: batch.ID, Phone: item.Phone,
				ExternalID: item.ExternalID, Private: private, Scene: item.Scene, ConsentRef: item.ConsentRef,
				Status: aivoice.Preparing, NextRun: time.Now().UTC()})
		}
		return tx.CreateInBatches(recipients, 50).Error
	})
	if err != nil {
		respondAIVoiceError(c, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	c.JSON(status, gin.H{"batch_id": batch.ID, "external_id": batch.ExternalID, "accepted": len(data.Items), "existing": !created})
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
	c.JSON(http.StatusOK, gin.H{"batch_id": batch.ID, "external_id": batch.ExternalID, "items": items, "stopped": batch.StoppedAt != nil})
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
			[]string{aivoice.Preparing, aivoice.Generating, aivoice.Review, aivoice.Queued})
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
	}
	var rows []aivoice.Recipient
	if err := database.Where("batch_id = ?", batch.ID).Order("external_id").Find(&rows).Error; err != nil {
		respondAIVoiceError(c, err)
		return
	}
	result := make([]entry, 0, len(rows))
	for _, row := range rows {
		tail := row.Phone[max(0, len(row.Phone)-4):]
		result = append(result, entry{row, "•••• " + tail})
	}
	c.JSON(http.StatusOK, gin.H{"batch": batch, "items": result})
}

func (s *Server) approveAIVoiceBatch(c *gin.Context) {
	database := s.aiVoiceDatabase(c)
	if database == nil {
		return
	}
	actor, ok := CurrentPrincipal(c)
	if !ok || s.resourceCatalog == nil {
		c.Status(http.StatusForbidden)
		return
	}
	var plan aivoice.Schedule
	if !decodeAIVoice(c, &plan, 4096) {
		return
	}
	if err := plan.Validate(); err != nil {
		respondAIVoiceError(c, err)
		return
	}
	pool, err := s.resourceCatalog.GetNumberPool(c.Request.Context(), plan.PoolID, actor.UserID, true)
	if err != nil || !pool.Enabled || len(pool.Members) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择启用且有成员的号码池"})
		return
	}
	id := c.Param("id")
	err = database.Transaction(func(tx *gorm.DB) error {
		var pending int64
		if err := tx.Model(&aivoice.Recipient{}).Where("batch_id = ? AND status IN ?", id, []string{aivoice.Preparing, aivoice.Generating}).Count(&pending).Error; err != nil {
			return err
		}
		if pending > 0 {
			return errAIVoicePending
		}
		now := time.Now().UTC()
		result := tx.Model(&aivoice.Recipient{}).Where("batch_id = ? AND status = ?", id, aivoice.Review).Updates(map[string]any{"status": aivoice.Queued, "next_run": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return errAIVoicePending
		}
		result = tx.Model(&aivoice.Batch{}).Where("id = ? AND approved_at IS NULL AND stopped_at IS NULL", id).Updates(map[string]any{
			"approved_by": actor.UserID, "approved_at": now, "pool_id": plan.PoolID, "time_zone": plan.TimeZone,
			"from": plan.From, "until": plan.Until, "retry_limit": plan.RetryLimit, "parallelism": plan.Parallelism})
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
		items := tx.Model(&aivoice.Recipient{}).Where("batch_id = ? AND status IN ?", id, []string{aivoice.Preparing, aivoice.Generating, aivoice.Review, aivoice.Queued})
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
	case errors.Is(err, aivoice.ErrInvalid):
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
	case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, os.ErrNotExist):
		c.JSON(http.StatusNotFound, gin.H{"message": "未找到批次或记录"})
	case errors.Is(err, aivoice.ErrConflict), errors.Is(err, errAIVoicePending):
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"message": "AI 外呼操作失败"})
	}
}
