package device

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yibaiba/hideck/pkg/logger"
)

const qmiCoreStartupInlineBudget = 1500 * time.Millisecond
const qmiCoreRetryAttemptBudget = 15 * time.Second

type qmiCoreStartResult struct {
	err   error
	retry bool
	abort bool
}

func runQMIStartCoreAttempt(parent context.Context, startCore func(context.Context) error, budget time.Duration) qmiCoreStartResult {
	if parent == nil {
		parent = context.Background()
	}
	if budget <= 0 {
		budget = qmiCoreStartupInlineBudget
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()

	err := startCore(ctx)
	if err == nil {
		return qmiCoreStartResult{}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return qmiCoreStartResult{err: err, retry: true}
	}
	if qmiStartCoreFailureShouldAbortWorker(err.Error()) {
		return qmiCoreStartResult{err: err, abort: true}
	}
	return qmiCoreStartResult{err: err, retry: true}
}

func runQMIStartCoreRetryAttempt(parent context.Context, startCore func(context.Context) error, budget time.Duration) error {
	if parent == nil {
		parent = context.Background()
	}
	if budget <= 0 {
		budget = qmiCoreRetryAttemptBudget
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	return startCore(ctx)
}

func (p *Pool) startQMICoreWithStartupBudget(worker *Worker, reason string) error {
	if worker == nil || worker.QMICore == nil {
		return nil
	}
	worker.markQMICoreStarting()
	p.markQMILifecycleStarting(worker, reason)

	budget := qmiCoreStartupInlineBudget
	if p.isCardOnlyQMI(worker) {
		budget = 5 * time.Second
	}
	result := runQMIStartCoreAttempt(p.ctx, worker.QMICore.StartCoreContext, budget)
	if result.err == nil {
		cleanupWorkerStartupSIMAuthLogicalChannels(worker)
		if _, resetErr := p.resetExistingQMIDataConnectionBeforePreference(worker, reason); resetErr != nil {
			logger.Warn(fmt.Sprintf("[%s] QMI Core 启动后清理已有数据连接失败，继续启动", worker.ID), "err", resetErr)
		}
		worker.clearQMICoreStarting()
		p.markQMIControlRecovered(worker, reason)
		logger.Debug(fmt.Sprintf("[%s] QMI Core 已启动，网络偏好将异步应用", worker.ID))
		return nil
	}
	if result.abort {
		worker.clearQMICoreStarting()
		return result.err
	}

	logger.Warn(fmt.Sprintf("[%s] 启动 QMI Core 未就绪，转入后台重试", worker.ID),
		"err", result.err,
		"startup_budget", budget.String())
	p.startQMICoreRetryLoop(worker)
	return nil
}

func (p *Pool) markQMILifecycleStarting(worker *Worker, reason string) {
	if p == nil || worker == nil || p.lifecycle == nil {
		return
	}
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = "qmi_start_core"
	}
	p.lifecycle.BeginRecovery(worker.ID, LifecyclePhaseQMIStarting, reason, qmiLifecycleRecoveryTTL)
}

func (p *Pool) startQMICoreRetryLoop(worker *Worker) {
	if worker == nil || worker.QMICore == nil {
		return
	}
	go func() {
		defer worker.clearQMICoreStarting()
		delay := 2 * time.Second
		wedgeStreak := 0
		for {
			select {
			case <-p.ctx.Done():
				return
			case <-worker.stop:
				return
			case <-time.After(delay):
			}

			select {
			case <-p.ctx.Done():
				return
			case <-worker.stop:
				return
			default:
			}

			p.markQMILifecycleStarting(worker, "qmi_start_core")
			if err := runQMIStartCoreRetryAttempt(p.ctx, worker.QMICore.StartCoreContext, qmiCoreRetryAttemptBudget); err == nil {
				logger.Info(fmt.Sprintf("[%s] QMI Core 已恢复启动", worker.ID))
				cleanupWorkerStartupSIMAuthLogicalChannels(worker)
				if _, resetErr := p.resetExistingQMIDataConnectionBeforePreference(worker, "qmi_core_recovered"); resetErr != nil {
					logger.Warn(fmt.Sprintf("[%s] QMI Core 恢复后清理既有数据连接失败，跳过自动应用网络偏好", worker.ID), "err", resetErr)
				} else {
					p.applyAfterQMIControlReady(worker, "qmi_core_recovered")
				}
				worker.clearQMICoreStarting()
				p.markQMIControlRecovered(worker, "qmi_core_recovered")
				return
			} else {
				if errors.Is(err, context.Canceled) {
					return
				}
				if p.maybeUnstickWedgedQMI(worker, err, &wedgeStreak) {
					delay = 2 * time.Second
					logger.Warn(fmt.Sprintf("[%s] 已复位本模组 USB，重新启动 QMI Core", worker.ID),
						"next_retry_in", delay.String())
					continue
				}
				if delay < 60*time.Second {
					delay *= 2
					if delay > 60*time.Second {
						delay = 60 * time.Second
					}
				}
				logger.Warn(fmt.Sprintf("[%s] 启动 QMI Core 失败(重试中)", worker.ID), "err", err, "next_retry_in", delay.String())
			}
		}
	}()
}
