package device

import (
	"context"
	"errors"
	"strings"
	"time"

	swusim "github.com/iniwex5/vowifi-go/engine/sim"
	"github.com/iniwex5/vowifi-go/runtimehost/identity"
	"github.com/yibaiba/hideck/internal/pcsc"
	innersim "github.com/yibaiba/hideck/internal/sim"
	"github.com/yibaiba/hideck/internal/terminal"
)

var (
	ErrRemoteSIMInvalidRequest  = errors.New("invalid remote SIM request")
	ErrRemoteSIMNotFound        = errors.New("remote SIM device not found")
	ErrRemoteSIMIdentityChanged = errors.New("remote SIM identity changed")
	ErrRemoteSIMBusy            = errors.New("remote SIM is busy or used by local phone service")
	ErrRemoteSIMUnavailable     = errors.New("remote SIM is unavailable")
	ErrRemoteSIMAuthRejected    = errors.New("remote SIM rejected authentication")
)

// ReadRemoteSIMIdentity reads the current card rather than exporting cached
// identity. The caller controls which terminal devices may serve remote SIMs.
func (p *Pool) ReadRemoteSIMIdentity(ctx context.Context, deviceID string) (terminal.SIMIdentity, error) {
	worker, verify, release, err := p.reserveRemoteSIM(ctx, deviceID)
	if err != nil {
		return terminal.SIMIdentity{}, err
	}
	defer release()
	identity, err := readRemoteSIMIdentity(ctx, worker)
	if err != nil {
		return terminal.SIMIdentity{}, err
	}
	if err := verify(); err != nil {
		return terminal.SIMIdentity{}, err
	}
	return identity, nil
}

// ReadRemoteSIMProfile samples the home network between live identity checks,
// so a card changed during the read cannot provide another card's carrier data.
func (p *Pool) ReadRemoteSIMProfile(ctx context.Context, deviceID string, expected terminal.SIMIdentity) (terminal.SIMProfile, error) {
	if expected.Validate() != nil {
		return terminal.SIMProfile{}, ErrRemoteSIMInvalidRequest
	}
	worker, verify, release, err := p.reserveRemoteSIM(ctx, deviceID)
	if err != nil {
		return terminal.SIMProfile{}, err
	}
	defer release()
	if err := checkRemoteSIMIdentity(ctx, worker, expected, verify); err != nil {
		return terminal.SIMProfile{}, err
	}
	homeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	mcc, mnc, homeErr := worker.Backend.GetNativeMCCMNC(homeCtx)
	cancel()
	if err := checkRemoteSIMIdentity(ctx, worker, expected, verify); err != nil {
		return terminal.SIMProfile{}, err
	}
	profile := terminal.SIMProfile{SIMIdentity: expected, MCC: strings.TrimSpace(mcc), MNC: strings.TrimSpace(mnc)}
	if homeErr != nil || profile.Validate() != nil {
		return terminal.SIMProfile{}, ErrRemoteSIMUnavailable
	}
	return profile, nil
}

// ReadRemoteSIMSMSC binds the address read to the same card before and after
// touching its SMS parameters. Changing profiles invalidates the reply.
func (p *Pool) ReadRemoteSIMSMSC(ctx context.Context, deviceID string, expected terminal.SIMIdentity) (terminal.SIMServiceCenter, error) {
	if expected.Validate() != nil {
		return terminal.SIMServiceCenter{}, ErrRemoteSIMInvalidRequest
	}
	worker, verify, release, err := p.reserveRemoteSIM(ctx, deviceID)
	if err != nil {
		return terminal.SIMServiceCenter{}, err
	}
	defer release()
	if err := checkRemoteSIMIdentity(ctx, worker, expected, verify); err != nil {
		return terminal.SIMServiceCenter{}, err
	}
	if worker.QMICore == nil {
		return terminal.SIMServiceCenter{}, ErrRemoteSIMUnavailable
	}
	readCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	address, err := worker.QMICore.ReadSIMSMSC(readCtx)
	cancel()
	if err != nil {
		return terminal.SIMServiceCenter{}, remoteSIMTransferError(err)
	}
	if err := checkRemoteSIMIdentity(ctx, worker, expected, verify); err != nil {
		return terminal.SIMServiceCenter{}, err
	}
	center := terminal.SIMServiceCenter{Address: address}
	if center.Validate() != nil {
		return terminal.SIMServiceCenter{}, ErrRemoteSIMUnavailable
	}
	return center, nil
}

// ReadRemoteSIMISIMIdentity reads the current subscription's IMS identity from
// its ISIM application. Check the live card around the complete channel session.
func (p *Pool) ReadRemoteSIMISIMIdentity(ctx context.Context, deviceID string, expected terminal.SIMIdentity) (terminal.SIMISIMIdentity, error) {
	if err := expected.Validate(); err != nil {
		return terminal.SIMISIMIdentity{}, ErrRemoteSIMInvalidRequest
	}
	worker, verify, release, err := p.reserveRemoteSIM(ctx, deviceID)
	if err != nil {
		return terminal.SIMISIMIdentity{}, err
	}
	defer release()
	if err := checkRemoteSIMIdentity(ctx, worker, expected, verify); err != nil {
		return terminal.SIMISIMIdentity{}, err
	}
	modem, err := BuildVoWiFiRuntimeModem(worker, worker.ID)
	if err != nil {
		return terminal.SIMISIMIdentity{}, ErrRemoteSIMUnavailable
	}
	provider, ok := modem.(identity.IMSIdentityProvider)
	if !ok {
		return terminal.SIMISIMIdentity{}, ErrRemoteSIMUnavailable
	}
	// The modem adapter may finish draining its logical channel after the
	// caller's deadline. Hold the slot until it returns and discard late data.
	result, readErr := provider.GetISIMIdentity()
	if ctx.Err() != nil {
		return terminal.SIMISIMIdentity{}, ctx.Err()
	}
	if err := checkRemoteSIMIdentity(ctx, worker, expected, verify); err != nil {
		return terminal.SIMISIMIdentity{}, err
	}
	if errors.Is(readErr, identity.ErrISIMUnavailable) {
		return terminal.SIMISIMIdentity{}, identity.ErrISIMUnavailable
	}
	if readErr != nil {
		return terminal.SIMISIMIdentity{}, remoteSIMTransferError(readErr)
	}
	reply := terminal.SIMISIMIdentity{IMPI: result.IMPI, IMPU: result.IMPU, Domain: result.Domain}
	if err := reply.Validate(); err != nil {
		return terminal.SIMISIMIdentity{}, ErrRemoteSIMUnavailable
	}
	return reply, nil
}

// AuthenticateRemoteSIM binds the challenge to the live ICCID and IMSI on both
// sides of the card operation. A synchronization failure carries AUTS on the
// wire, so the cloud runtime can ask the network to resynchronize.
func (p *Pool) AuthenticateRemoteSIM(ctx context.Context, deviceID string, request terminal.SIMAKARequest) (terminal.SIMAKAResult, error) {
	if err := request.Validate(); err != nil {
		return terminal.SIMAKAResult{}, ErrRemoteSIMInvalidRequest
	}
	worker, verify, release, err := p.reserveRemoteSIM(ctx, deviceID)
	if err != nil {
		return terminal.SIMAKAResult{}, err
	}
	defer release()
	expected := terminal.SIMIdentity{ICCID: request.ICCID, IMSI: request.IMSI}
	if err := checkRemoteSIMIdentity(ctx, worker, expected, verify); err != nil {
		return terminal.SIMAKAResult{}, err
	}
	provider := BuildAKAProvider(worker, worker.ID)
	if provider == nil {
		return terminal.SIMAKAResult{}, ErrRemoteSIMUnavailable
	}
	// Modem AKA is synchronous and may outlive the transport deadline. Keep
	// the slot reserved until the modem returns, then discard canceled results.
	result, err := calculateRemoteSIMAKA(provider, request)
	if ctx.Err() != nil {
		return terminal.SIMAKAResult{}, ctx.Err()
	}
	if err != nil && !errors.Is(err, swusim.ErrSyncFailure) {
		return terminal.SIMAKAResult{}, remoteSIMAKAError(err)
	}
	if err := checkRemoteSIMIdentity(ctx, worker, expected, verify); err != nil {
		return terminal.SIMAKAResult{}, err
	}
	reply := terminal.SIMAKAResult{RES: result.RES, CK: result.CK, IK: result.IK, AUTS: result.AUTS}
	if errors.Is(err, swusim.ErrSyncFailure) {
		reply = terminal.SIMAKAResult{AUTS: result.AUTS}
	}
	if err := reply.Validate(); err != nil {
		return terminal.SIMAKAResult{}, ErrRemoteSIMUnavailable
	}
	return reply, nil
}

func calculateRemoteSIMAKA(provider swusim.AKAProvider, request terminal.SIMAKARequest) (swusim.AKAResult, error) {
	if request.Preference != "" {
		if preferred, ok := provider.(innersim.AKAWithPreferenceProvider); ok {
			return preferred.CalculateAKAWithPreference(request.RAND, request.AUTN, request.Preference)
		}
		if request.Preference == innersim.AKAAppPreferenceISIMStrict {
			if isim, ok := provider.(swusim.ISIMAKAProvider); ok {
				return isim.CalculateISIMAKA(request.RAND, request.AUTN)
			}
			return swusim.AKAResult{}, ErrRemoteSIMUnavailable
		}
	}
	return provider.CalculateAKA(request.RAND, request.AUTN)
}

func remoteSIMAKAError(err error) error {
	if errors.Is(err, swusim.ErrAuthFailure) || errors.Is(err, pcsc.ErrAKARejected) {
		return ErrRemoteSIMAuthRejected
	}
	return remoteSIMTransferError(err)
}

func remoteSIMTransferError(err error) error {
	switch {
	case errors.Is(err, swusim.ErrAPDUBusy):
		return ErrRemoteSIMBusy
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		return context.Canceled
	default:
		return ErrRemoteSIMUnavailable
	}
}

func checkRemoteSIMIdentity(ctx context.Context, worker *Worker, expected terminal.SIMIdentity, verify func() error) error {
	identity, err := readRemoteSIMIdentity(ctx, worker)
	if err != nil {
		return err
	}
	if normalizeSIMIdentityForCompare(identity.ICCID) != normalizeSIMIdentityForCompare(expected.ICCID) || identity.IMSI != expected.IMSI {
		return ErrRemoteSIMIdentityChanged
	}
	return verify()
}

func readRemoteSIMIdentity(ctx context.Context, worker *Worker) (terminal.SIMIdentity, error) {
	iccid, imsi, err := readVoWiFiStartIdentity(ctx, worker)
	if ctx.Err() != nil {
		return terminal.SIMIdentity{}, ctx.Err()
	}
	if err != nil {
		return terminal.SIMIdentity{}, ErrRemoteSIMUnavailable
	}
	identity := terminal.SIMIdentity{ICCID: iccid, IMSI: imsi}
	if err := identity.Validate(); err != nil {
		return terminal.SIMIdentity{}, ErrRemoteSIMUnavailable
	}
	return identity, nil
}

func (p *Pool) reserveRemoteSIM(ctx context.Context, deviceID string) (*Worker, func() error, func(), error) {
	deviceID = strings.TrimSpace(deviceID)
	if p == nil || deviceID == "" {
		return nil, nil, nil, ErrRemoteSIMNotFound
	}
	worker := p.GetWorker(deviceID)
	if worker == nil {
		return nil, nil, nil, ErrRemoteSIMNotFound
	}
	if worker.Backend == nil {
		return nil, nil, nil, ErrRemoteSIMUnavailable
	}
	if p.isCardOnlyQMI(worker) && worker.isQMICoreStarting() {
		return nil, nil, nil, ErrRemoteSIMUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	releaseOperation, err := p.AcquireDeviceOperation(deviceID)
	if err != nil {
		return nil, nil, nil, ErrRemoteSIMBusy
	}
	// Do not queue multiple challenges at a busy slot. This lock also protects
	// the line against an eSIM switch, policy change or worker replacement.
	transition := p.policyTransitionFor(deviceID)
	if !transition.TryLock() {
		releaseOperation()
		return nil, nil, nil, ErrRemoteSIMBusy
	}
	release := func() {
		transition.Unlock()
		releaseOperation()
	}
	owner := capturePolicyOwner(worker, transition)
	verify := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := p.validatePolicyOwner(owner, transition); err != nil {
			return ErrRemoteSIMIdentityChanged
		}
		p.mu.RLock()
		phoneEnabled := PhoneServiceEnabled(worker.Config)
		p.mu.RUnlock()
		if phoneEnabled || p.voWiFiHost().Starting(deviceID) || p.GetVoWiFiAppForDevice(deviceID) != nil ||
			(p.modemVoiceCtl != nil && p.modemVoiceCtl.ActiveCall(deviceID) != nil) ||
			(p.volteCtl != nil && p.volteCtl.ActiveCall(deviceID) != nil) || p.NativeVoLTEStatus(deviceID).IMSEnabled {
			return ErrRemoteSIMBusy
		}
		return nil
	}
	if err := verify(); err != nil {
		release()
		return nil, nil, nil, err
	}
	if p.IsTerminalSIMReserved(deviceID) {
		if err := p.verifyTerminalSIMRFOff(ctx, worker); err != nil {
			release()
			return nil, nil, nil, err
		}
	}
	return worker, verify, release, nil
}
