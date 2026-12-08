package api

import (
	"context"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yibaiba/hideck/internal/aivoice"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/outbound"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

type voiceScriptModel interface {
	Available() bool
	DraftOutreach(context.Context, callquality.OutreachDraft) (string, error)
	ApproveOutreach(context.Context, string) (bool, error)
	SynthOutreach(context.Context, string) ([]byte, error)
}

type localOutreachEngine struct {
	callquality.DeepSeek
	directory string
}

func (engine localOutreachEngine) SynthOutreach(ctx context.Context, text string) ([]byte, error) {
	return callquality.SynthOutreach(ctx, engine.directory, text)
}

type aiVoiceWorker struct {
	db         *gorm.DB
	directory  string
	encryption cipher.AEAD
	model      voiceScriptModel
	cancel     context.CancelFunc
	done       chan struct{}
}

func StartAIVoice(s *Server, recordingDirectory string) {
	if db.DB == nil {
		return
	}
	directory := filepath.Join(filepath.Dir(recordingDirectory), "ai-voice")
	encryption, err := aivoice.LocalEncryption(directory)
	if err != nil {
		logger.Error("初始化 AI 外呼存储失败", "err", err)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	worker := &aiVoiceWorker{db: db.DB, directory: directory, encryption: encryption, model: localOutreachEngine{DeepSeek: callquality.LocalDeepSeek(), directory: directory}, cancel: cancel, done: make(chan struct{})}
	s.aiVoice = worker
	go worker.run(ctx, s)
}

func (w *aiVoiceWorker) run(ctx context.Context, server *Server) {
	defer close(w.done)
	database := w.db.WithContext(ctx)
	// A restart may happen after the carrier received a dial. An uncertain
	// attempt needs review and must never be sent again automatically.
	if err := database.Model(&aivoice.Recipient{}).Where("status = ?", aivoice.Dialing).
		Updates(map[string]any{"status": aivoice.Failed, "failure": "interrupted_review"}).Error; err != nil {
		logger.Error("恢复 AI 外呼任务状态失败", "err", err)
		return
	}
	if err := database.Model(&aivoice.Recipient{}).Where("status = ?", aivoice.Generating).Update("status", aivoice.Preparing).Error; err != nil {
		logger.Error("恢复 AI 话术生成任务失败", "err", err)
		return
	}

	// Retire any retries queued by old releases without losing their call results.
	if err := database.Model(&aivoice.Recipient{}).
		Where("status = ? AND (attempts > 0 OR call_id <> '')", aivoice.Queued).
		Update("status", aivoice.Failed).Error; err != nil {
		logger.Error("恢复 AI 外呼待拨记录失败", "err", err)
		return
	}

	var operations sync.WaitGroup
	defer operations.Wait()
	generation := make(chan struct{}, 1)
	var activeDevices, numberCooldown sync.Map
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if w.model.Available() && len(generation) == 0 {
			item, batch, err := w.claimPreparation(ctx)
			if err != nil && ctx.Err() == nil {
				logger.Warn("领取 AI 话术任务失败", "err", err)
			}
			if item.ID != "" && err == nil {
				generation <- struct{}{}
				operations.Go(func() {
					defer func() { <-generation }()
					w.prepare(ctx, item, batch)
				})
			}
		}
		err := w.dispatchReadyCalls(ctx, server, time.Now(), &activeDevices, &numberCooldown, &operations)
		if err != nil && ctx.Err() == nil {
			logger.Warn("调度 AI 外呼任务失败", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

func (w *aiVoiceWorker) claimPreparation(ctx context.Context) (aivoice.Recipient, aivoice.Batch, error) {
	db := w.db.WithContext(ctx)
	var item aivoice.Recipient
	var batch aivoice.Batch
	err := db.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		err := tx.Raw(`UPDATE ai_voice_recipients SET status = ? WHERE id = (
			SELECT r.id FROM ai_voice_recipients AS r JOIN ai_voice_batches AS b ON b.id = r.batch_id
			WHERE r.status = ? AND r.next_run <= ? AND b.stopped_at IS NULL
			ORDER BY r.next_run, r.id LIMIT 1) RETURNING *`, aivoice.Generating, aivoice.Preparing, now).Scan(&item).Error
		if err != nil || item.ID == "" {
			return err
		}
		return tx.Take(&batch, "id = ?", item.BatchID).Error
	})
	return item, batch, err
}

func (w *aiVoiceWorker) prepare(parent context.Context, item aivoice.Recipient, batch aivoice.Batch) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	state, reason, script := aivoice.Failed, "generation_failed", item.Script
	var err error
	if script == "" {
		var healthCondition string
		healthCondition, err = aivoice.OpenHealthCondition(w.encryption, item)
		draft := callquality.OutreachDraft{Scene: aivoice.ScenePrompt(item.Scene), HealthCondition: healthCondition}
		if item.ClassStartsAt != nil && item.Scene == aivoice.SceneClassReminder {
			draft.CourseName = item.CourseName
			draft.ClassTime = aivoice.ClassTimeForSpeech(*item.ClassStartsAt)
		}
		if err == nil {
			var body string
			body, err = w.model.DraftOutreach(ctx, draft)
			if err == nil {
				script = batch.WrapScript(body)
			}
		}
	}
	if err == nil {
		var approved bool
		approved, err = w.model.ApproveOutreach(ctx, script)
		if err == nil && !approved {
			reason = "script_rejected"
		}
		if err == nil && approved {
			var pcm []byte
			pcm, err = w.model.SynthOutreach(ctx, script)
			if err == nil {
				err = aivoice.WriteAudio(w.directory, item.ID, pcm)
			}
			if err == nil {
				state, reason = aivoice.Review, ""
			} else {
				reason = "synthesis_failed"
			}
		}
	}
	if parent.Err() != nil {
		state, reason = aivoice.Preparing, ""
	}
	persist, finish := context.WithTimeout(context.Background(), 5*time.Second)
	defer finish()
	result := w.db.WithContext(persist).Model(&aivoice.Recipient{}).Where("id = ? AND status = ?", item.ID, aivoice.Generating).
		Updates(map[string]any{"status": state, "failure": reason, "script": script})
	if result.Error != nil {
		logger.Warn("保存 AI 话术任务结果失败", "recipient_id", item.ID, "err", result.Error)
	}
	if result.Error != nil || result.RowsAffected != 1 || state != aivoice.Review {
		_ = os.Remove(aivoice.AudioPath(w.directory, item.ID))
	}
}

func (w *aiVoiceWorker) dueBatches(ctx context.Context, now time.Time) ([]aivoice.Batch, error) {
	var batches []aivoice.Batch
	err := w.db.WithContext(ctx).Table("ai_voice_batches b").Select("b.*").
		Where("b.approved_at IS NOT NULL AND b.stopped_at IS NULL AND (b.starts_at IS NULL OR b.starts_at <= ?)", now.UTC()).
		Where("EXISTS (SELECT 1 FROM ai_voice_recipients r WHERE r.batch_id = b.id AND r.status = ? AND r.next_run <= ? AND COALESCE(r.attempts,0) = 0 AND COALESCE(r.call_id,'') = '')", aivoice.Queued, now.UTC()).
		Order("b.approved_at, b.id").Find(&batches).Error
	return batches, err
}

func (w *aiVoiceWorker) claimDial(ctx context.Context, now time.Time, id string) (bool, error) {
	result := w.db.WithContext(ctx).Model(&aivoice.Recipient{}).
		Where("id = ? AND status = ? AND next_run <= ? AND COALESCE(attempts,0) = 0 AND COALESCE(call_id,'') = ''", id, aivoice.Queued, now.UTC()).
		Where("EXISTS (SELECT 1 FROM ai_voice_batches b WHERE b.id = ai_voice_recipients.batch_id AND b.approved_at IS NOT NULL AND b.stopped_at IS NULL AND (b.starts_at IS NULL OR b.starts_at <= ?))", now.UTC()).
		Updates(map[string]any{"status": aivoice.Dialing, "failure": ""})
	return result.RowsAffected == 1, result.Error
}

var (
	errAIVoiceStop   = errors.New("AI voice batch stopped or permission revoked")
	errAIVoiceOptOut = errors.New("AI voice recipient opted out")
	errAIVoiceWait   = errors.New("AI voice line unavailable")
)

func (w *aiVoiceWorker) dial(parent context.Context, item aivoice.Recipient, batch aivoice.Batch, place func(context.Context, []int16) (phone.PromptResult, error)) error {
	ctx, cancel := context.WithTimeout(parent, 4*time.Minute)
	defer cancel()
	var call phone.PromptResult
	err := w.canDial(ctx, batch, item)
	if err == nil {
		pcm, readErr := os.ReadFile(aivoice.AudioPath(w.directory, item.ID))
		if readErr != nil || len(pcm) == 0 || len(pcm)%2 != 0 || len(pcm) > 2*60*callquality.OutreachSampleRate {
			err = errors.New("prepared audio unavailable")
		} else {
			samples := make([]int16, len(pcm)/2)
			for i := range samples {
				samples[i] = int16(binary.LittleEndian.Uint16(pcm[2*i:]))
			}
			call, err = place(ctx, samples)
		}
	}
	state, reason := classifyAIVoice(call, err)
	attempts := item.Attempts
	if call.CallID != "" {
		attempts++
	}
	due := time.Now().UTC()
	if state == aivoice.Queued {
		due = due.Add(3 * time.Second)
	}
	persist, finish := context.WithTimeout(context.Background(), 8*time.Second)
	defer finish()
	database := w.db.WithContext(persist)
	if state == aivoice.Queued {
		switch err := w.canDial(persist, batch, item); {
		case errors.Is(err, errAIVoiceStop):
			state, reason = aivoice.Canceled, "batch_stopped"
		case errors.Is(err, errAIVoiceOptOut):
			state, reason = aivoice.Stopped, "opted_out"
		}
	}
	result := database.Model(&aivoice.Recipient{}).Where("id = ? AND status = ?", item.ID, aivoice.Dialing).
		Updates(map[string]any{"status": state, "failure": reason, "answered": call.Answered, "call_id": call.CallID, "attempts": attempts, "next_run": due})
	if result.Error != nil {
		logger.Warn("保存 AI 外呼结果失败", "recipient_id", item.ID, "err", result.Error)
		return err
	}
	if state != aivoice.Queued {
		_ = os.Remove(aivoice.AudioPath(w.directory, item.ID))
	}
	return err
}

func classifyAIVoice(call phone.PromptResult, err error) (state, reason string) {
	switch {
	case call.Played:
		return aivoice.Played, ""
	case call.Answered && err != nil:
		return aivoice.Failed, "playback_failed"
	case call.Answered:
		return aivoice.Failed, "hung_up_during_playback"
	case errors.Is(err, errAIVoiceStop):
		return aivoice.Canceled, "batch_stopped"
	case errors.Is(err, errAIVoiceOptOut):
		return aivoice.Stopped, "opted_out"
	case call.CallID == "" && errors.Is(err, errAIVoiceWait):
		return aivoice.Queued, "line_wait"
	case call.Status == phone.StatusBusy || call.Outcome == "busy":
		return aivoice.Failed, "busy"
	case call.Status == phone.StatusDeclined || call.Outcome == "remote_declined":
		return aivoice.Failed, "declined"
	case call.Outcome == "no_answer":
		return aivoice.Failed, "no_answer"
	default:
		return aivoice.Failed, "dial_failed"
	}
}

func (w *aiVoiceWorker) canDial(ctx context.Context, batch aivoice.Batch, item aivoice.Recipient) error {
	db := w.db.WithContext(ctx)
	var current aivoice.Batch
	if err := db.Take(&current, "id = ?", batch.ID).Error; err != nil {
		return err
	}
	if current.StoppedAt != nil {
		return errAIVoiceStop
	}
	var count int64
	if err := db.Model(&identity.User{}).Where("id = ? AND role = ? AND disabled_at IS NULL", current.ApprovedBy, identity.RoleAdmin).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return errAIVoiceStop
	}
	if err := db.Model(&aivoice.Suppression{}).Where("enterprise_id = ? AND phone = ?", current.EnterpriseID, item.Phone).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return errAIVoiceOptOut
	}
	if strings.TrimSpace(item.ConsentRef) == "" && !current.ContactAuthorized {
		return errAIVoiceStop
	}
	if !current.CanDial(time.Now()) {
		return errAIVoiceWait
	}
	return nil
}

func (s *Server) placeAIVoiceCall(ctx context.Context, batch aivoice.Batch, item aivoice.Recipient, line aiVoiceLine, samples []int16) (phone.PromptResult, error) {
	candidate := line.candidate
	if batch.PoolID != "" {
		candidate.PoolID = batch.PoolID
	}
	reservation, err := s.dispatcher.Reserve(ctx, dispatch.ReserveInput{
		UserID: batch.ApprovedBy, PoolID: candidate.PoolID, Callee: item.Phone,
	}, []dispatch.Candidate{candidate})
	if errors.Is(err, dispatch.ErrNoResource) {
		return phone.PromptResult{}, errAIVoiceWait
	}
	if err != nil {
		return phone.PromptResult{}, err
	}
	lease := reservation.Lease
	managed := &managedOutboundLease{Reservation: reservation, Resource: line.resource}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		s.releaseManagedOutbound(cleanup, managed, "ai_voice_attempt_closed", nil)
	}()
	// A card can move or go offline while a batch is selecting its lines.
	route, exists := s.routingDevice(ctx, lease.DeviceID)
	if !exists || !route.Online || !route.VoiceReady || route.Busy || route.Switching ||
		!sameICCID(route.ICCID, line.resource.Profile.ICCID) {
		return phone.PromptResult{}, errAIVoiceWait
	}
	if err := s.transitionManagedOutbound(ctx, managed, dispatch.LeaseRegistering); err != nil {
		return phone.PromptResult{}, err
	}
	if err := s.transitionManagedOutbound(ctx, managed, dispatch.LeaseReady); err != nil {
		return phone.PromptResult{}, err
	}
	number, err := s.resourceCatalog.GetPhoneNumber(ctx, lease.NumberID)
	if err != nil || number.SubscriptionProfileID == nil || *number.SubscriptionProfileID != lease.ProfileID ||
		number.E164 != line.resource.Number.E164 || strings.EqualFold(number.Status, "disabled") || strings.EqualFold(number.Status, "suspended") {
		return phone.PromptResult{}, errAIVoiceWait
	}
	destination, err := checkOutboundDestination(number, item.Phone, line.resource.Profile.IMSI)
	if err != nil {
		return phone.PromptResult{}, errors.Join(errAIVoiceWait, err)
	}
	if err := s.aiVoice.canDial(ctx, batch, item); err != nil {
		return phone.PromptResult{}, err
	}
	result, err := s.phone.PlayOutboundPrompt(ctx, phone.StartCallRequest{
		Owner: batch.ApprovedBy, DeviceID: lease.DeviceID, Callee: item.Phone, DialDestination: destination,
		PoolID: lease.PoolID, CardID: lease.CardID, ProfileID: lease.ProfileID, NumberID: lease.NumberID,
		SourceNumber: line.resource.Number.E164, ExpectedICCID: line.resource.Profile.ICCID, RequestID: lease.RequestID, ResourceLeaseID: lease.ID,
	}, samples, callquality.OutreachSampleRate, func(callID string) error {
		// Record the linked call before playback so recovery can show it even
		// if the process stops during the call.
		if err := s.aiVoice.db.WithContext(ctx).Model(&aivoice.Recipient{}).Where("id = ?", item.ID).Update("call_id", callID).Error; err != nil {
			return err
		}
		return s.bindManagedOutbound(ctx, managed, callID)
	})
	if result.CallID != "" {
		managed.finished = true // The phone service terminal observer owns this lease.
	}
	var limited *outbound.LimitedError
	if result.CallID == "" && (errors.Is(err, phone.ErrDeviceBusy) ||
		(errors.As(err, &limited) && limited.Reason == "source_number_daily")) {
		err = errors.Join(errAIVoiceWait, err)
	}
	return result, err
}
