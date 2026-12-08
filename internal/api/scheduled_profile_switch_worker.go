package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/esim"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/mbn"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

const (
	terminalScheduledProfileSwitch = "business.profile.scheduled_switch"
	profileSwitchPending           = "pending"
	profileSwitchWaiting           = "waiting"
	profileSwitchRunning           = "running"
	profileSwitchDone              = "completed"
	profileSwitchFailed            = "failed"
	profileSwitchCanceled          = "canceled"
	profileSwitchPollInterval      = 5 * time.Second
	profileSwitchRetryInterval     = 10 * time.Second
	profileSwitchParallelism       = 4
)

var errScheduledSwitchBusy = errors.New("设备正在通话或执行其他线路操作")

type profileSwitchScheduler struct {
	database *gorm.DB
	execute  func(context.Context, db.ScheduledProfileSwitch) (status, message string)
	cancel   context.CancelFunc
	done     chan struct{}
}

func (s *Server) StartScheduledProfileSwitches() {
	if s.scheduledProfileSwitches != nil || db.DB == nil || s.pool == nil || s.dispatcher == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	worker := &profileSwitchScheduler{
		database: db.DB, execute: s.executeScheduledProfileSwitch, cancel: cancel, done: make(chan struct{}),
	}
	if err := worker.recover(ctx, time.Now().UTC()); err != nil {
		cancel()
		logger.Error("恢复定时切卡计划失败", "err", err)
		return
	}
	s.scheduledProfileSwitches = worker
	go worker.run(ctx)
}

func (w *profileSwitchScheduler) recover(ctx context.Context, now time.Time) error {
	return w.database.WithContext(ctx).Model(&db.ScheduledProfileSwitch{}).Where("status = ?", profileSwitchRunning).
		Updates(map[string]any{"status": profileSwitchWaiting, "message": "恢复后核对切换状态", "next_attempt_at": now}).Error
}

func (w *profileSwitchScheduler) claim(ctx context.Context, now time.Time) (db.ScheduledProfileSwitch, error) {
	var task db.ScheduledProfileSwitch
	err := w.database.WithContext(ctx).Raw(`
		UPDATE scheduled_profile_switches SET status = ?, message = ''
		WHERE id = (
			SELECT job.id FROM scheduled_profile_switches job
			WHERE job.status IN (?, ?) AND job.next_attempt_at <= ?
			AND NOT EXISTS (
				SELECT 1 FROM scheduled_profile_switches other
				WHERE other.device_id = job.device_id
				AND (other.status = ? OR (other.status IN (?, ?) AND
					(other.scheduled_at < job.scheduled_at OR
					 (other.scheduled_at = job.scheduled_at AND other.id < job.id))))
			)
			ORDER BY job.next_attempt_at, job.scheduled_at, job.id LIMIT 1
		)
		RETURNING *`, profileSwitchRunning, profileSwitchPending, profileSwitchWaiting, now,
		profileSwitchRunning, profileSwitchPending, profileSwitchWaiting).Scan(&task).Error
	return task, err
}

func (w *profileSwitchScheduler) run(ctx context.Context) {
	defer close(w.done)
	var active sync.WaitGroup
	defer active.Wait()
	ticker := time.NewTicker(profileSwitchPollInterval)
	defer ticker.Stop()
	slots := make(chan struct{}, profileSwitchParallelism)
	for ctx.Err() == nil {
		for len(slots) < cap(slots) && ctx.Err() == nil {
			task, err := w.claim(ctx, time.Now().UTC())
			if err != nil {
				if ctx.Err() == nil {
					logger.Error("读取待执行定时切卡失败", "err", err)
				}
				break
			}
			if task.ID == "" {
				break
			}
			slots <- struct{}{}
			active.Go(func() {
				defer func() { <-slots }()
				attempt, cancel := context.WithTimeout(ctx, manualProfileSwitchTimeout)
				defer cancel()
				status, message := w.execute(attempt, task)
				if ctx.Err() != nil {
					status, message = profileSwitchWaiting, "恢复后核对切换状态"
				}
				if err := w.finish(task.ID, status, message); err != nil {
					logger.Error("保存定时切卡结果失败", "task_id", task.ID, "err", err)
				}
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *profileSwitchScheduler) finish(id, status, message string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now().UTC()
	update := map[string]any{"status": status, "message": message}
	if status == profileSwitchWaiting {
		update["next_attempt_at"] = now.Add(profileSwitchRetryInterval)
	} else {
		update["finished_at"] = now
	}
	return w.database.WithContext(ctx).Model(&db.ScheduledProfileSwitch{}).
		Where("id = ? AND status = ?", id, profileSwitchRunning).Updates(update).Error
}

func (s *Server) executeScheduledProfileSwitch(ctx context.Context, task db.ScheduledProfileSwitch) (string, string) {
	var allowed int64
	if err := s.scheduledProfileSwitches.database.WithContext(ctx).Model(&identity.User{}).
		Where("id = ? AND role = ? AND disabled_at IS NULL", task.CreatedBy, identity.RoleAdmin).
		Count(&allowed).Error; err != nil {
		return profileSwitchWaiting, "等待管理员账号校验"
	}
	if allowed == 0 {
		return profileSwitchFailed, "创建者已无管理员权限"
	}
	route, exists := s.routingDevice(ctx, task.DeviceID)
	if !exists || !route.Online {
		return profileSwitchWaiting, "等待设备上线"
	}
	if route.Busy || route.Switching || s.scheduledSwitchHasPlatformCall(task.DeviceID) {
		return profileSwitchWaiting, "等待通话结束或设备空闲"
	}
	if sameICCID(route.ICCID, task.ICCID) {
		return profileSwitchDone, "目标档案已启用"
	}
	reservation, err := s.dispatcher.ReserveMaintenance(ctx, dispatch.MaintenanceInput{
		UserID: task.CreatedBy, Operation: "scheduled_profile_switch", DeviceID: task.DeviceID,
		CardID: "scheduled_euicc:" + task.EID, ProfileID: "scheduled_profile:" + task.ICCID,
	})
	if err != nil {
		return profileSwitchWaiting, "设备已占用，等待空闲"
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.dispatcher.Release(releaseCtx, reservation.Lease.ID, "", ""); err != nil {
			logger.Warn("释放定时切卡线路锁失败", "task_id", task.ID, "err", err)
		}
	}()
	if s.scheduledSwitchHasPlatformCall(task.DeviceID) {
		return profileSwitchWaiting, "等待通话结束"
	}
	if node, local, remote := terminal.ParseDeviceKey(task.DeviceID); remote {
		if s.networkTerminals == nil {
			return profileSwitchWaiting, "等待终端连接"
		}
		reply, err := s.networkTerminals.Call(ctx, node, terminal.Request{
			Operation: terminalScheduledProfileSwitch, DeviceID: local,
			Params: map[string]string{"iccid": task.ICCID, "aid": task.AID, "eid": task.EID},
		})
		if err != nil {
			return profileSwitchWaiting, "等待终端返回并核对切换状态"
		}
		if s.terminalResources != nil {
			s.terminalResources.mu.Lock()
			delete(s.terminalResources.byTerminal, node)
			s.terminalResources.mu.Unlock()
		}
		switch reply.Status {
		case http.StatusOK:
			return profileSwitchDone, "目标档案已启用"
		case http.StatusConflict, http.StatusServiceUnavailable:
			return profileSwitchWaiting, "等待通话结束或设备空闲"
		case http.StatusPreconditionFailed:
			return profileSwitchFailed, "当前 eUICC 与计划指定的卡不一致"
		case http.StatusNotFound:
			return profileSwitchWaiting, "等待支持定时切卡的终端上线"
		default:
			return profileSwitchFailed, "终端切换失败，请检查目标档案和设备状态"
		}
	}
	err = s.switchLocalProfileWhileIdle(ctx, task.DeviceID, task.ICCID, task.AID, task.EID)
	switch {
	case err == nil:
		return profileSwitchDone, "目标档案已启用"
	case errors.Is(err, esim.ErrSwitchCardChanged):
		return profileSwitchFailed, "当前 eUICC 与计划指定的卡不一致"
	case scheduledSwitchRetryable(err):
		return profileSwitchWaiting, "等待通话结束或设备空闲"
	default:
		return profileSwitchFailed, "切换失败，请检查目标档案和设备状态"
	}
}

func (s *Server) scheduledSwitchHasPlatformCall(deviceID string) bool {
	if s.phone == nil {
		return false
	}
	for _, call := range s.phone.Active("") {
		if call.DeviceID == deviceID {
			return true
		}
	}
	return false
}

func (s *Server) switchLocalProfileWhileIdle(ctx context.Context, id, iccid, aid, eid string) error {
	unlock := s.pool.AcquireManagedDeviceMutation(id)
	defer unlock()
	return s.pool.SwitchESIMProfileWhileIdleAndWait(ctx, id, iccid, aid, eid, func() (func(), error) {
		w := s.pool.GetWorker(id)
		if w == nil || !w.GetCachedHealthy() || s.pool.IsESIMSwitching(id) || s.scheduledSwitchHasPlatformCall(id) {
			return nil, errScheduledSwitchBusy
		}
		if native := s.pool.NativeVoLTEController(); native != nil && native.ActiveCall(id) != nil {
			return nil, errScheduledSwitchBusy
		}
		if modem := s.pool.ModemVoiceController(); modem != nil && modem.ActiveCall(id) != nil {
			return nil, errScheduledSwitchBusy
		}
		if s.voiceGW != nil {
			release, ok := s.voiceGW.PauseCallsWhileIdle(id)
			if !ok {
				return nil, errScheduledSwitchBusy
			}
			return release, nil
		}
		return func() {}, nil
	})
}

func scheduledSwitchRetryable(err error) bool {
	return errors.Is(err, errScheduledSwitchBusy) || errors.Is(err, esim.ErrOperationInProgress) ||
		errors.Is(err, mbn.ErrConflict) || errors.Is(err, context.DeadlineExceeded) ||
		esim.ClassifySwitchProfileError(err) == esim.SwitchProfileErrorCATBusy
}

func (s *Server) handleTerminalScheduledProfileSwitch(ctx context.Context, request terminal.Request) terminal.Reply {
	id, iccid, aid, eid := request.DeviceID, request.Params["iccid"], request.Params["aid"], request.Params["eid"]
	if id == "" || db.CanonicalICCID(iccid) == "" || strings.TrimSpace(aid) == "" || strings.TrimSpace(eid) == "" {
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	if s.pool == nil || s.pool.GetWorker(id) == nil {
		return terminal.Reply{Status: http.StatusServiceUnavailable}
	}
	err := s.switchLocalProfileWhileIdle(ctx, id, iccid, aid, eid)
	switch {
	case err == nil:
		return terminal.Reply{Status: http.StatusOK}
	case errors.Is(err, esim.ErrSwitchCardChanged):
		return terminal.Reply{Status: http.StatusPreconditionFailed}
	case scheduledSwitchRetryable(err):
		return terminal.Reply{Status: http.StatusConflict}
	default:
		return terminal.Reply{Status: http.StatusUnprocessableEntity}
	}
}
