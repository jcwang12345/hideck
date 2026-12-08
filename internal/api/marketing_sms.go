package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/yibaiba/hideck/internal/automation"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const marketingSMSLifetime = 72 * time.Hour

func marketingSMSScope(principal identity.Principal) string {
	if principal.EnterpriseID != "" {
		return "enterprise:" + principal.EnterpriseID
	}
	if principal.Role == identity.RoleAdmin {
		return "platform"
	}
	return "user:" + principal.UserID
}

func (s *Server) handleGetMarketingSMSWindow(c *gin.Context) {
	window, err := db.ReadMarketingSMSWindow(db.DB.WithContext(c.Request.Context()))
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "读取短信发送策略失败"})
		return
	}
	c.JSON(http.StatusOK, window)
}

func (s *Server) handleUpdateMarketingSMSWindow(c *gin.Context) {
	var window db.MarketingSMSWindow
	if c.ShouldBindJSON(&window) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请输入开始和结束时间"})
		return
	}
	if err := db.ValidateMarketingSMSWindow(window.Start, window.End); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	principal, _ := CurrentPrincipal(c)
	window.ID = 1
	s.marketingSMSMu.Lock()
	defer s.marketingSMSMu.Unlock()
	var rescheduled int
	err := db.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		previous, err := db.ReadMarketingSMSWindow(tx)
		if err != nil {
			return err
		}
		if err := tx.Save(&window).Error; err != nil {
			return err
		}
		rescheduled, err = db.RescheduleMarketingSMS(tx, window, time.Now().UTC(), "", "")
		if err != nil {
			return err
		}
		return resourcecatalog.NewService(tx).RecordAudit(c.Request.Context(), principal.UserID,
			"marketing_sms.window_updated", "system_settings", "marketing_sms", gin.H{
				"previous": previous, "current": window, "rescheduled": rescheduled,
			})
	})
	if err != nil {
		logger.Error("保存营销短信策略失败", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"message": "保存短信发送策略失败"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"start": window.Start, "end": window.End, "rescheduled": rescheduled})
}

func (s *Server) handleSaveMarketingSMSRecipient(c *gin.Context) {
	var input struct {
		db.MarketingSMSRecipient
		UserID string `json:"user_id"`
		OptOut bool   `json:"opt_out"`
	}
	if c.ShouldBindJSON(&input) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "收件人参数有误"})
		return
	}
	recipient := input.MarketingSMSRecipient
	recipient.Phone = db.MarketingSMSPhone(recipient.Phone)
	recipient.Region = strings.ToUpper(strings.TrimSpace(recipient.Region))
	recipient.ConsentRef = strings.TrimSpace(recipient.ConsentRef)
	regionOK := len(recipient.Region) == 2 && recipient.Region[0] >= 'A' && recipient.Region[0] <= 'Z' &&
		recipient.Region[1] >= 'A' && recipient.Region[1] <= 'Z'
	_, zoneErr := db.MarketingSMSLocalTime(recipient.Timezone)
	if recipient.Phone == "" || (!input.OptOut && (!regionOK || zoneErr != nil || recipient.ConsentRef == "" ||
		db.ValidateMarketingSMSWindow(recipient.RegionStart, recipient.RegionEnd) != nil)) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请输入收件人号码、已核实的州代码、IANA 时区、州规则时段和授权记录编号"})
		return
	}
	actor, _ := CurrentPrincipal(c)
	recipient.SenderScope = marketingSMSScope(actor)
	if input.UserID != "" {
		user, err := s.identityService.GetUser(c.Request.Context(), input.UserID)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "找不到发送账号"})
			return
		}
		recipient.SenderScope = marketingSMSScope(identity.Principal{UserID: user.ID, Role: user.Role, EnterpriseID: user.EnterpriseID})
	}
	s.marketingSMSMu.Lock()
	defer s.marketingSMSMu.Unlock()
	now := time.Now().UTC()
	err := db.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		current, err := db.FindMarketingSMSRecipient(tx, recipient.SenderScope, recipient.Phone)
		if err != nil && !errors.Is(err, db.ErrSMSMarketingConsent) {
			return err
		}
		if input.OptOut {
			recipient.OptedOutAt = &now
			if err == nil {
				current.OptedOutAt = &now
				recipient = current
			}
		} else {
			recipient.OptedOutAt = current.OptedOutAt
		}
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&recipient).Error; err != nil {
			return err
		}
		window, err := db.ReadMarketingSMSWindow(tx)
		if err != nil {
			return err
		}
		if _, err := db.RescheduleMarketingSMS(tx, window, now, recipient.SenderScope, recipient.Phone); err != nil {
			return err
		}
		return resourcecatalog.NewService(tx).RecordAudit(c.Request.Context(), actor.UserID,
			"marketing_sms.recipient_updated", "marketing_sms_recipient", recipient.SenderScope,
			gin.H{"phone": recipient.Phone, "region": recipient.Region, "timezone": recipient.Timezone, "opt_out": input.OptOut,
				"consent_ref": recipient.ConsentRef, "region_start": recipient.RegionStart, "region_end": recipient.RegionEnd})
	})
	if err != nil {
		logger.Error("保存营销短信收件人失败", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"message": "保存收件人规则失败"})
		return
	}
	c.JSON(http.StatusOK, recipient)
}

type marketingSMSRequest struct {
	Send            *sendSMSRequest  `json:"send,omitempty"`
	Task            *automation.Task `json:"task,omitempty"`
	PlatformService bool             `json:"platform_service,omitempty"`
}

type queuedMarketingSMS struct {
	db.MarketingSMSJob
	Timezone string `json:"timezone"`
}

func (s *Server) queueMarketingSMS(ctx context.Context, principal identity.Principal, phone, sourceICCID string, request marketingSMSRequest) (queuedMarketingSMS, error) {
	s.marketingSMSMu.Lock()
	defer s.marketingSMSMu.Unlock()
	return s.queueMarketingSMSLocked(ctx, principal, phone, sourceICCID, request)
}

func (s *Server) queueMarketingSMSLocked(ctx context.Context, principal identity.Principal, phone, sourceICCID string, request marketingSMSRequest) (queuedMarketingSMS, error) {
	if db.DB == nil {
		return queuedMarketingSMS{}, errors.New("短信队列暂不可用")
	}
	body, err := json.Marshal(request)
	if err != nil {
		return queuedMarketingSMS{}, err
	}
	now := time.Now().UTC()
	job := queuedMarketingSMS{MarketingSMSJob: db.MarketingSMSJob{
		ID: uuid.NewString(), SenderScope: marketingSMSScope(principal), UserID: principal.UserID, Phone: phone,
		Request: body, SourceICCID: db.CanonicalICCID(sourceICCID), State: "queued", ExpiresAt: now.Add(marketingSMSLifetime),
	}}
	err = db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		window, err := db.ReadMarketingSMSWindow(tx)
		if err != nil {
			return err
		}
		recipient, err := db.FindMarketingSMSRecipient(tx, job.SenderScope, job.Phone)
		if err != nil {
			return err
		}
		job.Timezone = recipient.Timezone
		job.SendAt, err = window.Next(now, recipient)
		if err != nil {
			return err
		}
		return tx.Create(&job.MarketingSMSJob).Error
	})
	return job, err
}

func (s *Server) handleGetMarketingSMSJob(c *gin.Context) {
	principal, _ := CurrentPrincipal(c)
	var job db.MarketingSMSJob
	query := db.DB.WithContext(c.Request.Context()).Where("id = ?", c.Param("id"))
	if principal.Role != identity.RoleAdmin {
		query = query.Where("user_id = ? AND sender_scope = ?", principal.UserID, marketingSMSScope(principal))
	}
	if err := query.Take(&job).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "短信排队记录不存在"})
		return
	}
	c.JSON(http.StatusOK, job)
}

func (s *Server) RunMarketingSMS(ctx context.Context) {
	if err := db.DB.WithContext(ctx).Model(&db.MarketingSMSJob{}).Where("state = ?", "sending").
		Updates(map[string]any{"state": "unknown", "request": nil}).Error; err != nil {
		logger.Error("恢复营销短信队列失败", "err", err)
		return
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := s.processMarketingSMS(ctx); err != nil && ctx.Err() == nil {
			logger.Warn("处理营销短信队列失败", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) processMarketingSMS(ctx context.Context) error {
	s.marketingSMSMu.Lock()
	defer s.marketingSMSMu.Unlock()
	database := db.DB.WithContext(ctx)
	var job db.MarketingSMSJob
	result := database.Where("state = ? AND send_at <= ?", "queued", time.Now().UTC()).Order("send_at, id").Take(&job)
	if errors.Is(result.Error, gorm.ErrRecordNotFound) {
		return nil
	}
	if result.Error != nil {
		return result.Error
	}
	return s.runMarketingSMSJob(ctx, database, job)
}

func (s *Server) runMarketingSMSJob(ctx context.Context, database *gorm.DB, job db.MarketingSMSJob) error {
	now := time.Now().UTC()
	if !now.Before(job.ExpiresAt) {
		return updateMarketingSMSState(database, job.ID, "queued", "expired")
	}
	window, err := db.ReadMarketingSMSWindow(database)
	if err != nil {
		return err
	}
	recipient, err := db.FindMarketingSMSRecipient(database, job.SenderScope, job.Phone)
	if errors.Is(err, db.ErrSMSMarketingConsent) {
		return updateMarketingSMSState(database, job.ID, "queued", "blocked")
	}
	if err != nil {
		return err
	}
	next, err := window.Next(now, recipient)
	switch {
	case errors.Is(err, db.ErrSMSMarketingOptOut):
		return updateMarketingSMSState(database, job.ID, "queued", "opted_out")
	case err != nil:
		return updateMarketingSMSState(database, job.ID, "queued", "blocked")
	case !next.Before(job.ExpiresAt):
		return updateMarketingSMSState(database, job.ID, "queued", "expired")
	case next.After(now):
		return database.Model(&db.MarketingSMSJob{}).Where("id = ? AND state = ?", job.ID, "queued").Update("send_at", next).Error
	}
	var request marketingSMSRequest
	if json.Unmarshal(job.Request, &request) != nil {
		return updateMarketingSMSState(database, job.ID, "queued", "blocked")
	}
	access := smsRequestAccess{principal: identity.Principal{UserID: job.UserID, Role: identity.RoleAdmin}}
	if request.Send != nil && !request.PlatformService {
		if s.identityService == nil {
			return errors.New("短信授权服务暂不可用")
		}
		user, err := s.identityService.GetUser(ctx, job.UserID)
		if errors.Is(err, identity.ErrUserNotFound) || (err == nil && user.DisabledAt != nil) {
			return updateMarketingSMSState(database, job.ID, "queued", "blocked")
		}
		if err != nil {
			return err
		}
		access.principal = identity.Principal{UserID: user.ID, Role: user.Role, EnterpriseID: user.EnterpriseID}
		access.rest = true
	}
	if task := request.Task; task != nil {
		current, err := db.NewAutomaticTaskStore(db.DB).GetTask(ctx, task.ID)
		if errors.Is(err, automation.ErrNotFound) || (err == nil &&
			(current.TaskType != task.TaskType || current.Environment != task.Environment ||
				current.DeviceID != task.DeviceID || current.ProfileICCID != task.ProfileICCID ||
				current.ProfileAID != task.ProfileAID || db.MarketingSMSPhone(current.Payload.Phone) != job.Phone ||
				current.Payload.Message != task.Payload.Message)) {
			return updateMarketingSMSState(database, job.ID, "queued", "blocked")
		}
		if err != nil {
			return err
		}
	}
	if marketingSMSScope(access.principal) != job.SenderScope {
		return updateMarketingSMSState(database, job.ID, "queued", "blocked")
	}
	claim := database.Model(&db.MarketingSMSJob{}).Where("id = ? AND state = ?", job.ID, "queued").Update("state", "sending")
	if claim.Error != nil || claim.RowsAffected != 1 {
		return claim.Error
	}
	sendCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	state := "blocked"
	if request.Send != nil {
		call := &businessCall{ctx: sendCtx, headers: make(http.Header)}
		s.sendSMSRequest(call, access, *request.Send, &job)
		switch call.status {
		case http.StatusOK:
			state = "submitted"
		case http.StatusAccepted:
			state = "unknown"
		default:
			state = "failed"
		}
		if response, ok := call.result.(gin.H); ok {
			if response["code"] == "sms_marketing_window_changed" {
				return nil
			}
			if response["code"] == "sms_marketing_opted_out" {
				state = "opted_out"
			}
		}
	} else if request.Task != nil {
		output, runErr := (&automaticTaskExecutor{server: s}).execute(sendCtx, *request.Task, func(string) error { return nil }, &job)
		switch {
		case errors.Is(runErr, errMarketingSMSRescheduled):
			return nil
		case runErr == nil:
			state = "submitted"
		default:
			state = "unknown"
			logger.Warn("营销短信自动任务未确认提交", "job_id", job.ID, "error", runErr, "output", output)
		}
	}
	finishCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer finish()
	return updateMarketingSMSState(db.DB.WithContext(finishCtx), job.ID, "sending", state)
}

func updateMarketingSMSState(database *gorm.DB, id, from, to string) error {
	changes := map[string]any{"state": to}
	if to != "queued" {
		changes["request"] = nil
	}
	return database.Model(&db.MarketingSMSJob{}).Where("id = ? AND state = ?", id, from).Updates(changes).Error
}

var errMarketingSMSRescheduled = errors.New("营销短信发送时段变化，已重新排队")

// Re-evaluate after line selection and immediately before submitting. A received STOP may have
// updated the recipient while the queue worker was acquiring a line.
func verifyMarketingSMSDispatch(ctx context.Context, job *db.MarketingSMSJob, iccid string) error {
	iccid = db.CanonicalICCID(iccid)
	if iccid == "" {
		return errors.New("无法核实营销短信的发件 SIM")
	}
	return db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		recipient, err := db.FindMarketingSMSRecipient(tx, job.SenderScope, job.Phone)
		if err != nil {
			return err
		}
		window, err := db.ReadMarketingSMSWindow(tx)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		next, err := window.Next(now, recipient)
		if err != nil {
			return err
		}
		if !next.Before(job.ExpiresAt) {
			return errors.New("营销短信已过期")
		}
		if next.After(now) {
			return errMarketingSMSRescheduled
		}
		return tx.Model(&db.MarketingSMSJob{}).Where("id = ? AND state = ?", job.ID, "sending").Updates(map[string]any{
			"source_iccid": iccid, "dispatched_at": now, "recipient_zone": recipient.Timezone,
			"recipient_region": recipient.Region, "policy_start": max(window.Start, recipient.RegionStart),
			"policy_end": min(window.End, recipient.RegionEnd), "consent_ref": recipient.ConsentRef,
		}).Error
	})
}

func rescheduleMarketingSMSDispatch(ctx context.Context, job *db.MarketingSMSJob) error {
	database := db.DB.WithContext(ctx)
	return database.Transaction(func(tx *gorm.DB) error {
		if err := updateMarketingSMSState(tx, job.ID, "sending", "queued"); err != nil {
			return err
		}
		window, err := db.ReadMarketingSMSWindow(tx)
		if err != nil {
			return err
		}
		_, err = db.RescheduleMarketingSMS(tx, window, time.Now().UTC(), job.SenderScope, job.Phone)
		return err
	})
}

func checkMarketingSMSJob(ctx context.Context, job *db.MarketingSMSJob, iccid string) error {
	err := verifyMarketingSMSDispatch(ctx, job, iccid)
	if errors.Is(err, errMarketingSMSRescheduled) {
		if updateErr := rescheduleMarketingSMSDispatch(ctx, job); updateErr != nil {
			return updateErr
		}
	}
	return err
}
