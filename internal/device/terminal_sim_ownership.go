package device

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
)

// ErrTerminalSIMReserved means the device is assigned to a cloud phone runtime.
var ErrTerminalSIMReserved = errors.New("设备线路已配置为云端托管")

// ErrRemoteSIMRadioNotOff reports a readable modem that did not confirm flight mode.
var ErrRemoteSIMRadioNotOff = errors.New("远程 SIM 的飞行模式未锁定")

// ReserveTerminalSIMDevices selects the card-only slots before the pool starts.
// Ownership remains fixed for this pool's lifetime, including worker replacement.
func (p *Pool) ReserveTerminalSIMDevices(ids []string) error {
	if p == nil {
		return errors.New("设备池未初始化")
	}
	reserved := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			return errors.New("云端托管设备 ID 不能为空")
		}
		reserved[id] = struct{}{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.terminalSIMOwnershipFrozen || len(p.workers) != 0 || len(p.rebuilding) != 0 {
		return errors.New("云端托管设备必须在设备池启动前配置")
	}
	p.terminalSIMDevices = reserved
	return nil
}

// IsTerminalSIMReserved reports whether a slot is assigned to the cloud.
func (p *Pool) IsTerminalSIMReserved(deviceID string) bool {
	if p == nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.isTerminalSIMReservedLocked(deviceID)
}

func (p *Pool) isTerminalSIMReservedLocked(deviceID string) bool {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" || deviceID == "*" {
		return false
	}
	_, reserved := p.terminalSIMDevices[deviceID]
	_, dedicated := p.terminalSIMDevices["*"]
	return reserved || dedicated
}

// TerminalSIMSlots lists configured card-only devices, including devices
// added to a dedicated terminal since it started.
func (p *Pool) TerminalSIMSlots() []string {
	slots := make([]string, 0)
	for _, cfg := range p.managedDevices() {
		if p.IsTerminalSIMReserved(cfg.ID) {
			slots = append(slots, cfg.ID)
		}
	}
	slices.Sort(slots)
	return slots
}

func (p *Pool) isCardOnlyQMI(worker *Worker) bool {
	return worker != nil && worker.Backend != nil && worker.Backend.Mode() == backend.BackendQMI &&
		p.IsTerminalSIMReserved(worker.ID)
}

// A background hardware read should defer to AKA or a policy change already in progress.
func (p *Pool) tryCardOnlyQMIPoll(worker *Worker) (func(), bool) {
	if !p.isCardOnlyQMI(worker) {
		return func() {}, true
	}
	if worker.isQMICoreStarting() {
		return nil, false
	}
	releaseOperation, err := p.AcquireDeviceOperation(worker.ID)
	if err != nil {
		return nil, false
	}
	transition := p.policyTransitionFor(worker.ID)
	if !transition.TryLock() {
		releaseOperation()
		return nil, false
	}
	return func() {
		transition.Unlock()
		releaseOperation()
	}, true
}

// projectTerminalSIMConfigLocked leaves the configured local policy available
// for handback while keeping the live worker in card-only mode. Caller holds p.mu.
func (p *Pool) projectTerminalSIMConfigLocked(deviceID string, cfg *config.DeviceConfig) bool {
	reserved := p.isTerminalSIMReservedLocked(deviceID)
	if reserved {
		cfg.VoWiFiEnabled = false
		cfg.NetworkEnabled = false
		cfg.AirplaneEnabled = true
	}
	return reserved
}

func (p *Pool) verifyTerminalSIMRFOff(ctx context.Context, worker *Worker) error {
	if worker.Backend.Mode() == backend.BackendQMI && worker.QMICore != nil {
		return verifyQMITerminalSIMRFOff(ctx, worker.QMICore.GetOperatingMode, func(ctx context.Context) (int, error) {
			if worker.Modem == nil || worker.ResolvedATPort() == "" {
				return 0, ErrRemoteSIMUnavailable
			}
			const atTimeout = 900 * time.Millisecond
			response, err := p.executeATContextFor(ctx, ATRequest{
				DeviceID: worker.ID, Command: "AT+CFUN?", Timeout: atTimeout,
			}, worker, atTimeout)
			if err != nil {
				return 0, err
			}
			if !worker.Modem.OwnsATRuntime() && !atFinalOK(response) {
				return 0, ErrRemoteSIMUnavailable
			}
			if value, ok := parseCFUN(response); ok {
				return value, nil
			}
			return 0, ErrRemoteSIMUnavailable
		})
	}
	const queryTimeout = 2 * time.Second
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	var mode backend.OperatingMode
	var err error
	backendMode := worker.Backend.Mode()
	switch {
	case backendMode == backend.BackendAT:
		// The AT backend's generic GetOperatingMode does not cancel queued
		// reads. Use the context-aware path for the same read-only command.
		var response string
		response, err = p.executeATContextFor(queryCtx, ATRequest{
			DeviceID: worker.ID, Command: "AT+CFUN?", Timeout: queryTimeout,
		}, worker, 0)
		// The AT runtime returns the payload only. The command executor
		// consumes its final OK and surfaces a final ERROR separately.
		if value, ok := parseCFUN(response); ok {
			mode = backend.OperatingMode(value)
		}
	default:
		mode, err = worker.Backend.GetOperatingMode(queryCtx)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || queryCtx.Err() != nil {
		return ErrRemoteSIMUnavailable
	}

	// QMI LowPower may return to Online autonomously. MBIM reports its
	// software radio switch as LowPower, so its observed RadioOff is safe.
	if isPersistFlightOperatingMode(mode) ||
		(backendMode == backend.BackendMBIM && mode == backend.ModeLowPower) {
		return nil
	}
	return ErrRemoteSIMRadioNotOff
}

func verifyQMITerminalSIMRFOff(
	ctx context.Context,
	queryQMI func(context.Context) (qmi.OperatingMode, error),
	queryAT func(context.Context) (int, error),
) error {
	qmiCtx, cancelQMI := context.WithTimeout(ctx, 2*time.Second)
	mode, err := queryQMI(qmiCtx)
	if err == nil {
		err = qmiCtx.Err()
	}
	cancelQMI()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		// The QMI enum for resetting the modem shares the numeric value
		// of the generic backend's RF-off mode.
		if mode == qmi.ModePersistLow {
			return nil
		}
		return ErrRemoteSIMRadioNotOff
	}
	if !qmiErrorIndicatesCTLWedged(err.Error()) && !qmiErrorIndicatesTransportDown(err.Error()) {
		return ErrRemoteSIMUnavailable
	}

	// A failed DMS query provides no operating mode. Read the same modem
	// over its AT port and require a live confirmation of flight mode.
	atCtx, cancelAT := context.WithTimeout(ctx, time.Second)
	defer cancelAT()
	value, err := queryAT(atCtx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || atCtx.Err() != nil {
		return ErrRemoteSIMUnavailable
	}
	if value != int(backend.ModeRFOff) {
		return ErrRemoteSIMRadioNotOff
	}
	return nil
}
