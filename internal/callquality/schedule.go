package callquality

import (
	"context"
	"sync"
	"time"

	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

const qualityCheckInterval = 30 * time.Minute
const qualityLoadInterval = 5 * time.Second

const SchedulePauseReason = "质检调度已暂停，符合条件后自动继续"

type ScheduleStatus struct {
	Occupied int       `json:"occupied"`
	Usable   int       `json:"usable"`
	State    string    `json:"state"`
	Next     time.Time `json:"next_check"`
}

// Schedule serializes admission for local and terminal jobs. Falling load can
// open a new work window only on a scheduled check.
type Schedule struct {
	load func(context.Context) (occupied, usable int)
	mu   sync.RWMutex
	info ScheduleStatus
	work context.Context
	stop context.CancelFunc
}

func NewSchedule(load func(context.Context) (occupied, usable int)) *Schedule {
	return &Schedule{load: load, info: ScheduleStatus{State: "unavailable"}}
}

func (s *Schedule) Status() *ScheduleStatus {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	info := s.info
	return &info
}

func (s *Schedule) update(ctx context.Context, now time.Time, occupied, usable int, hasWork bool) (paused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info.Occupied, s.info.Usable = occupied, usable
	due := !now.Before(s.info.Next)
	if due && (usable > 0 || !s.info.Next.IsZero()) {
		s.info.Next = now.Truncate(qualityCheckInterval).Add(qualityCheckInterval)
	}
	switch {
	case usable <= 0:
		s.info.State = "unavailable"
	case occupied*2 >= usable:
		s.info.State = "busy"
	case !hasWork:
		s.info.State = "idle"
	case s.work != nil || due:
		if s.work == nil {
			s.work, s.stop = context.WithCancel(ctx)
		}
		s.info.State = "running"
		return false
	default:
		s.info.State = "waiting"
	}
	if s.stop != nil {
		s.stop()
		s.work, s.stop = nil, nil
		return true
	}
	return false
}

func (s *Schedule) workContext(ctx context.Context) (context.Context, func()) {
	if s == nil {
		return ctx, func() {}
	}
	s.mu.RLock()
	window := s.work
	s.mu.RUnlock()
	if window == nil || window.Err() != nil {
		return nil, func() {}
	}
	work, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(window, cancel)
	return work, func() {
		stop()
		cancel()
	}
}

func (w Worker) monitorSchedule(ctx context.Context) {
	ticker := time.NewTicker(qualityLoadInterval)
	defer ticker.Stop()
	var nextSweep time.Time
	var previousState string
	for ctx.Err() == nil {
		now := time.Now().UTC()
		if !now.Before(nextSweep) {
			if err := w.recoverTerminalLeases(ctx, now); err != nil && ctx.Err() == nil {
				logger.Warn("回收过期的插卡终端质检任务失败", "err", err)
			}
			nextSweep = now.Add(30 * time.Second)
		}
		occupied, usable := w.Schedule.load(ctx)
		var hasWork bool
		err := w.DB.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM call_quality_jobs AS q
			JOIN voice_call_records AS c ON c.call_id = q.call_id
			WHERE q.status IN (?, ?) AND c.recording_name <> ''
			AND (q.enterprise_id = 'user:' || c.user_id OR EXISTS
				(SELECT 1 FROM call_quality_enterprise_access WHERE enterprise_id = q.enterprise_id AND enabled)))`,
			Queued, Processing).Scan(&hasWork).Error
		if err != nil && ctx.Err() == nil {
			logger.Warn("检查待处理质检录音失败", "err", err)
		}
		if w.Schedule.update(ctx, now, occupied, usable, err == nil && hasWork) {
			if err := w.pauseTerminalLeases(ctx, now); err != nil && ctx.Err() == nil {
				logger.Warn("暂停插卡终端质检任务失败", "err", err)
			}
		}
		status := w.Schedule.Status()
		if hasWork && status.State != previousState {
			logger.Info("质检调度状态变化", "state", status.State, "occupied", occupied, "usable", usable, "next_check", status.Next)
		}
		previousState = status.State
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

const remoteQualityInFlight = `status = ? AND remote_duration_ms IS NULL AND semantic_rows IS NULL
	AND call_id IN (SELECT c.call_id FROM voice_call_records AS c WHERE instr(c.device_id, '~') > 0)`

func (w Worker) pauseTerminalLeases(ctx context.Context, now time.Time) error {
	lease := w.DB.WithContext(ctx).Model(&Job{}).Where(remoteQualityInFlight, Processing)
	return returnQualityJob(lease, now).Error
}

func (w Worker) recoverTerminalLeases(ctx context.Context, now time.Time) error {
	result := w.DB.WithContext(ctx).Exec(`UPDATE call_quality_jobs
		SET status = CASE WHEN attempts >= 3 THEN ? ELSE ? END, run_token = '', next_run = ?, updated_at = ?, failure = ?
		WHERE next_run <= ? AND `+remoteQualityInFlight,
		Failed, Queued, now.Add(30*time.Second), now, "终端任务续租超时", now, Processing)
	if result.Error == nil && result.RowsAffected > 0 {
		logger.Warn("已回收续租超时的终端质检任务", "count", result.RowsAffected)
	}
	return result.Error
}

func returnQualityJob(lease *gorm.DB, now time.Time) *gorm.DB {
	return lease.Updates(map[string]any{
		"status": Queued, "run_token": "", "next_run": now, "failure": SchedulePauseReason,
		"attempts": gorm.Expr("MAX(0, attempts - 1)"),
	})
}
