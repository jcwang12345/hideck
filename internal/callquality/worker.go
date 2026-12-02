package callquality

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Worker struct {
	DB        *gorm.DB
	Directory string
	Whisper   Whisper
	DeepSeek  DeepSeek
}

func AuthorizedCapture(database *gorm.DB, ctx context.Context, userID string) (string, bool) {
	var owner struct {
		Role, EnterpriseID string
		Enabled            bool
	}
	err := database.WithContext(ctx).Table("users AS u").
		Select("u.role, u.enterprise_id, COALESCE(access.enabled, false) AS enabled").
		Joins("LEFT JOIN call_quality_enterprise_access AS access ON access.enterprise_id = u.enterprise_id").
		Where("u.id = ? AND u.disabled_at IS NULL", userID).Take(&owner).Error
	if err != nil {
		return "", false
	}
	if owner.Role == "admin" {
		return "user:" + userID, true
	}
	return owner.EnterpriseID, owner.EnterpriseID != "" && owner.Enabled
}

func Enqueue(tx *gorm.DB, callID, scope, mode string) error {
	row := Job{CallID: callID, EnterpriseID: scope, Status: Queued, AudioMode: mode, NextRun: time.Now().UTC()}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error
}

func (w Worker) Run(ctx context.Context) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		processed, err := w.process(ctx)
		if err != nil && ctx.Err() == nil {
			logger.Warn("通话质检后台任务异常", "err", err)
		}
		if processed && err == nil {
			continue
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
		}
	}
}

func (w Worker) process(ctx context.Context) (bool, error) {
	whisperAvailable := w.Whisper.Available()
	database := w.DB.WithContext(ctx)
	now := time.Now().UTC()
	var job Job
	var recording struct {
		RecordingName   string
		Direction       string
		DurationSeconds int64
	}
	err := database.Transaction(func(tx *gorm.DB) error {
		// Claim before reading to avoid a concurrent writer upgrading a SQLite read transaction.
		var claimed struct{ CallID string }
		err := tx.Raw(`UPDATE call_quality_jobs SET status = ?, attempts = attempts + 1, run_token = ?, next_run = ?, updated_at = ?
			WHERE call_id = (
				SELECT q.call_id FROM call_quality_jobs AS q JOIN voice_call_records AS c ON c.call_id = q.call_id
				WHERE q.status IN (?, ?) AND q.next_run <= ? AND c.recording_name <> '' AND (? OR q.semantic_rows IS NOT NULL)
				AND (q.enterprise_id = 'user:' || c.user_id OR EXISTS
					(SELECT 1 FROM call_quality_enterprise_access WHERE enterprise_id = q.enterprise_id AND enabled))
				ORDER BY q.next_run, q.call_id LIMIT 1
			) RETURNING call_id`, Processing, uuid.NewString(), now.Add(60*time.Minute), now, Queued, Processing, now, whisperAvailable).Scan(&claimed).Error
		if err != nil {
			return err
		}
		if claimed.CallID == "" {
			return gorm.ErrRecordNotFound
		}
		if err := tx.First(&job, "call_id = ?", claimed.CallID).Error; err != nil {
			return err
		}
		return tx.Table("voice_call_records").Select("recording_name", "direction", "duration_seconds").Where("call_id = ?", job.CallID).Take(&recording).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	jobContext, cancel := context.WithTimeout(ctx, 55*time.Minute)
	defer cancel()
	segments, mode, duration := job.Segments, job.AudioMode, recording.DurationSeconds*1000
	var runErr error
	if len(job.SemanticRows) == 0 {
		segments, mode, duration, runErr = w.Whisper.Transcribe(jobContext, w.Directory, recording.RecordingName, job.AudioMode, recording.DurationSeconds)
	} else {
		for _, row := range segments {
			duration = max(duration, row.EndMS)
		}
	}
	if ctx.Err() != nil {
		reset, finish := context.WithTimeout(context.Background(), 3*time.Second)
		defer finish()
		return false, w.DB.WithContext(reset).Model(&Job{}).Where("call_id = ? AND run_token = ?", job.CallID, job.RunToken).
			Updates(map[string]any{"status": Queued, "next_run": time.Now().UTC(), "attempts": gorm.Expr("MAX(0, attempts - 1)")}).Error
	}
	update := map[string]any{"status": Ready, "failure": "", "run_token": ""}
	if runErr != nil {
		update["status"], update["failure"] = Failed, "本地语音转写失败，可重试"
		switch {
		case errors.Is(runErr, os.ErrNotExist):
			update["failure"] = "录音源文件不可用"
		case errors.Is(runErr, ErrAudioLong):
			update["failure"] = ErrAudioLong.Error()
		case jobContext.Err() != nil:
			update["failure"] = "本地语音转写超时"
		case job.Attempts < 3:
			update["status"], update["next_run"] = Queued, now.Add(time.Duration(job.Attempts)*30*time.Second)
		}
	} else {
		var rules []Rule
		if err := database.Where("scope = ? AND enabled = ?", job.EnterpriseID, true).Order("name, id").Find(&rules).Error; err != nil {
			return false, err
		}
		update["audio_mode"] = mode
		semanticContext, endSemantic := context.WithTimeout(ctx, 2*time.Minute)
		findings := w.DeepSeek.Assess(semanticContext, rules, job.SemanticRows, mode, recording.Direction, duration)
		w.DeepSeek.TranslateApproved(semanticContext, segments, job.SemanticRows)
		endSemantic()
		if ctx.Err() != nil {
			reset, finish := context.WithTimeout(context.Background(), 3*time.Second)
			defer finish()
			return false, w.DB.WithContext(reset).Model(&Job{}).Where("call_id = ? AND run_token = ?", job.CallID, job.RunToken).
				Updates(map[string]any{"status": Queued, "next_run": time.Now().UTC(), "attempts": gorm.Expr("MAX(0, attempts - 1)")}).Error
		}
		segmentsJSON, err := JSON(segments)
		if err != nil {
			return false, err
		}
		findingsJSON, err := JSON(findings)
		if err != nil {
			return false, err
		}
		update["segments"], update["findings"] = segmentsJSON, findingsJSON
		update["semantic_rows"] = nil
	}
	result := database.Model(&Job{}).Where("call_id = ? AND run_token = ?", job.CallID, job.RunToken).Updates(update)
	if result.Error == nil && result.RowsAffected == 1 && runErr == nil && job.AudioMode != "mixed" {
		_ = os.Remove(filepath.Join(w.Directory, Sidecar(recording.RecordingName)))
	}
	return true, result.Error
}
