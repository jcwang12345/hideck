package device

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/outbound"
	"github.com/yibaiba/hideck/internal/phonelookup"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

type OutboundLimiter interface {
	Consume(context.Context, outbound.Request) error
}

// SetOutboundLimiter is configured by the application before workers start.
func (p *Pool) SetOutboundLimiter(limiter OutboundLimiter) {
	p.outboundMu.Lock()
	defer p.outboundMu.Unlock()
	p.outboundLimiter = limiter
}

var ErrOutboundLimiterUnavailable = errors.New("外发额度服务未初始化")

func (p *Pool) CallNumberDailyLimit() (outbound.CallNumberDaily, error) {
	p.outboundMu.RLock()
	defer p.outboundMu.RUnlock()
	limiter, ok := p.outboundLimiter.(*outbound.Limiter)
	if !ok {
		return outbound.CallNumberDaily{}, ErrOutboundLimiterUnavailable
	}
	return limiter.CallNumberDailyLimit(), nil
}

// Finish in-flight quota checks before saving and applying a new setting.
// The replacement limiter continues using the same persistent usage store.
func (p *Pool) SaveCallNumberDailyLimit(perDay int, persist func(outbound.CallNumberDaily) error) (outbound.CallNumberDaily, error) {
	p.outboundMu.Lock()
	defer p.outboundMu.Unlock()
	current, ok := p.outboundLimiter.(*outbound.Limiter)
	if !ok {
		return outbound.CallNumberDaily{}, ErrOutboundLimiterUnavailable
	}
	next, err := current.WithCallNumberDailyLimit(perDay)
	if err != nil {
		return outbound.CallNumberDaily{}, err
	}
	setting := next.CallNumberDailyLimit()
	if err := persist(setting); err != nil {
		return outbound.CallNumberDaily{}, err
	}
	p.outboundLimiter = next
	return setting, nil
}

var outboundNumber = regexp.MustCompile(`^\+?[0-9*#]{1,32}$`)

func (p *Pool) AuthorizeOutboundCall(ctx context.Context, id, number string) error {
	if !outboundNumber.MatchString(strings.TrimSpace(number)) {
		return errors.New("无效的外呼号码")
	}
	return p.consumeOutbound(ctx, p.GetWorker(id), outbound.Request{Kind: outbound.Call, Units: 1}, nil)
}

func (p *Pool) acquireOutboundOperation(worker *Worker) (func(), error) {
	if p == nil || worker == nil {
		return nil, errors.New("outbound operation requires an active device")
	}
	releaseDevice, err := p.AcquireDeviceOperation(worker.ID)
	if err != nil {
		return nil, err
	}
	transition := p.policyTransitionFor(worker.ID)
	transition.Lock()
	return func() {
		transition.Unlock()
		releaseDevice()
	}, nil
}

type outboundSMSRequest struct {
	Worker     *Worker
	To, Text   string
	Options    smscodec.SubmitOptions
	CheckOwner func() error
}

func (p *Pool) authorizeSMS(ctx context.Context, request outboundSMSRequest) error {
	parts, err := countOutboundSMSParts(request.To, request.Text, request.Options)
	if err != nil {
		return err
	}
	return p.consumeOutbound(ctx, request.Worker, outbound.Request{Kind: outbound.SMS, Units: parts}, request.CheckOwner)
}

func countOutboundSMSParts(to, message string, options smscodec.SubmitOptions) (int, error) {
	if !outboundNumber.MatchString(strings.TrimSpace(to)) || strings.TrimSpace(message) == "" {
		return 0, errors.New("短信号码或内容无效")
	}
	parts, _, err := smscodec.BuildSubmitTPDUsWithOptions(to, message, options)
	return len(parts), err
}

// AuthorizeTerminalSMS charges the same per-card and per-segment limits as a
// local worker. The caller must have verified the terminal's current card.
func (p *Pool) AuthorizeTerminalSMS(ctx context.Context, iccid, destination, text string, options smscodec.SubmitOptions) error {
	parts, err := countOutboundSMSParts(destination, text, options)
	if err != nil {
		return err
	}
	iccid = db.CanonicalICCID(iccid)
	if iccid == "" {
		return ErrSMSIdentityUnknown
	}
	p.outboundMu.RLock()
	defer p.outboundMu.RUnlock()
	if p.outboundLimiter == nil {
		return ErrOutboundLimiterUnavailable
	}
	return p.outboundLimiter.Consume(ctx, outbound.Request{Kind: outbound.SMS, Units: parts, ICCID: iccid})
}

// A queued operation must not spend one SIM's budget on another.
func (p *Pool) outboundOwnerCheck(w *Worker) func() error {
	sim := currentSIMOwnership(w)
	return func() error {
		if p != nil && (w == nil || p.GetWorker(w.ID) != w || currentSIMOwnership(w) != sim || p.IsESIMSwitching(w.ID)) {
			return errors.New("等待外发期间设备或 SIM 已变更，请重新操作")
		}
		return nil
	}
}

func (p *Pool) consumeOutbound(ctx context.Context, w *Worker, request outbound.Request, checkOwner func() error) error {
	if p == nil {
		return nil
	}
	if w != nil {
		if err := p.CheckMBNIdle(w.ID); err != nil {
			return err
		}
	}
	p.outboundMu.RLock()
	defer p.outboundMu.RUnlock()
	limiter := p.outboundLimiter
	// Embedding hosts/tests may omit the optional policy; main always installs it.
	if limiter == nil {
		return nil
	}
	sim := currentSIMOwnership(w)
	if checkOwner != nil {
		if err := checkOwner(); err != nil {
			return err
		}
	} else if w == nil || p.GetWorker(w.ID) != w || p.IsESIMSwitching(w.ID) {
		return errors.New("设备或 SIM 正在变更，不能发起外发请求")
	}
	attempt := outbound.Request{ICCID: sim.iccid, Kind: request.Kind, Units: request.Units}
	if scope, ok := limiter.(interface{ RequiresSourceNumber() bool }); request.Kind == outbound.Call && ok && scope.RequiresSourceNumber() {
		imsi := w.GetCachedIMSI()
		source, err := db.GetOutboundSourceNumber(db.SMSIdentity{ICCID: sim.iccid, IMSI: imsi})
		if err != nil {
			return err
		}
		attempt.SourceNumber = phonelookup.CanonicalWithRegion(source, PhoneNumberRegionForIMSI(imsi))
	}
	if err := limiter.Consume(contextOrBackground(ctx), attempt); err != nil {
		return err
	}
	if checkOwner != nil {
		return checkOwner()
	}
	if p.GetWorker(w.ID) != w || currentSIMOwnership(w) != sim || p.IsESIMSwitching(w.ID) {
		return errors.New("记录额度期间设备或 SIM 已变更，请重新操作")
	}
	return nil
}

func (p *Pool) CheckSMSWindow() error {
	p.outboundMu.RLock()
	limiter := p.outboundLimiter
	p.outboundMu.RUnlock()
	if window, ok := limiter.(interface{ CheckSMSWindow() error }); ok {
		return window.CheckSMSWindow()
	}
	return nil
}

// AuthorizeTerminalCall applies the center's shared quota using the verified
// identity of the SIM in a connected terminal.
func (p *Pool) AuthorizeTerminalCall(ctx context.Context, destination, iccid, source string) error {
	if !outboundNumber.MatchString(strings.TrimSpace(destination)) || db.CanonicalICCID(iccid) == "" || source == "" {
		return errors.New("远端线路缺少有效的外呼号码或 SIM 标识")
	}
	p.outboundMu.RLock()
	defer p.outboundMu.RUnlock()
	if p.outboundLimiter == nil {
		return ErrOutboundLimiterUnavailable
	}
	return p.outboundLimiter.Consume(ctx, outbound.Request{Kind: outbound.Call, Units: 1, ICCID: db.CanonicalICCID(iccid), SourceNumber: source})
}

func (p *Pool) GuardTerminalDial(ctx context.Context, deviceID, iccid string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.IsTerminalSIMReserved(deviceID) {
		return nil, ErrTerminalSIMReserved
	}
	worker := p.GetWorker(deviceID)
	release, err := p.acquireOutboundOperation(worker)
	if err != nil {
		return nil, err
	}
	if owner := db.CanonicalICCID(iccid); owner == "" || owner != db.CanonicalICCID(worker.CurrentICCID()) ||
		!worker.GetCachedHealthy() || p.IsESIMSwitching(deviceID) || p.GetWorker(deviceID) != worker {
		release()
		return nil, errors.New("远端设备 SIM 已变更")
	}
	if err := p.CheckMBNIdle(deviceID); err != nil {
		release()
		return nil, err
	}
	return release, nil
}
