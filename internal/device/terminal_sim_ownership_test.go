package device

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
)

func TestDedicatedTerminalExportsNewConfiguredSlotsInCardOnlyMode(t *testing.T) {
	p := NewPool(nil)
	t.Cleanup(p.cancel)
	require.NoError(t, p.ReserveTerminalSIMDevices([]string{"*"}))
	devices := []config.DeviceConfig{{ID: "slot-1"}}
	p.managedDeviceSource = func() []config.DeviceConfig { return devices }
	require.Equal(t, []string{"slot-1"}, p.TerminalSIMSlots())
	devices = append(devices, config.DeviceConfig{ID: "slot-2"})
	require.Equal(t, []string{"slot-1", "slot-2"}, p.TerminalSIMSlots())
	cfg := config.DeviceConfig{ID: "slot-2", VoWiFiEnabled: true, NetworkEnabled: true}
	p.mu.Lock()
	reserved := p.projectTerminalSIMConfigLocked(cfg.ID, &cfg)
	p.mu.Unlock()
	require.True(t, reserved)
	require.True(t, cfg.AirplaneEnabled)
	require.False(t, cfg.VoWiFiEnabled)
	require.False(t, cfg.NetworkEnabled)
}

func TestTerminalSIMQMIReadsFlightModeOverATWhenDMSIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		qmiMode qmi.OperatingMode
		qmiErr  error
		atMode  int
		atErr   error
		useAT   bool
		want    error
	}{
		{name: "QMI confirms", qmiMode: qmi.ModePersistLow},
		{name: "QMI reports reset", qmiMode: qmi.ModeReset, want: ErrRemoteSIMRadioNotOff},
		{name: "QMI reports online", qmiMode: qmi.ModeOnline, want: ErrRemoteSIMRadioNotOff},
		{name: "AT confirms after timeout", qmiErr: context.DeadlineExceeded, atMode: 4, useAT: true},
		{name: "AT reports online after timeout", qmiErr: context.DeadlineExceeded, atMode: 1, useAT: true, want: ErrRemoteSIMRadioNotOff},
		{name: "AT unavailable", qmiErr: context.DeadlineExceeded, atErr: context.DeadlineExceeded, useAT: true, want: ErrRemoteSIMUnavailable},
		{name: "Explicit QMI failure", qmiErr: errors.New("operation unsupported"), want: ErrRemoteSIMUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			err := verifyQMITerminalSIMRFOff(t.Context(), func(context.Context) (qmi.OperatingMode, error) {
				return tc.qmiMode, tc.qmiErr
			}, func(context.Context) (int, error) {
				called = true
				return tc.atMode, tc.atErr
			})
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, tc.useAT, called)
		})
	}
}

type cardOnlyQMIBackendStub struct {
	workerStartupIdentityBackendStub
	servingReads int
	iccidReads   int
}

func (s *cardOnlyQMIBackendStub) GetServingSystem(ctx context.Context) (*backend.ServingSystem, error) {
	s.servingReads++
	return s.workerStartupIdentityBackendStub.GetServingSystem(ctx)
}

func (s *cardOnlyQMIBackendStub) GetICCIDLive(ctx context.Context) (string, error) {
	s.iccidReads++
	return s.workerStartupIdentityBackendStub.GetICCIDLive(ctx)
}

func TestTerminalSIMCardOnlyQMIBootAndPollPreserveLiveIdentity(t *testing.T) {
	initDevicePhoneNumberTestDB(t)
	p := NewPool(nil)
	t.Cleanup(p.cancel)
	const reserved = "remote-slot"
	require.NoError(t, p.ReserveTerminalSIMDevices([]string{reserved}))
	addSlot := func(id, imei, iccid string) (*Worker, *cardOnlyQMIBackendStub) {
		source := &cardOnlyQMIBackendStub{}
		source.mode = backend.BackendQMI
		source.liveICCID, source.liveIMSI, source.simInserted = iccid, "310240000000001", true
		w := &Worker{ID: id, Pool: p, Backend: source, Config: config.DeviceConfig{ModemIMEI: imei}}
		require.NoError(t, p.registerWorkerStarting(w))
		return w, source
	}
	remote, card := addSlot(reserved, "860000000000457", "remote-test-card")
	local, modem := addSlot("local-slot", "860000000000458", "local-test-card")
	_, err := p.refreshIdentityAndApplyCardPolicy(remote, "startup_post_apply")
	require.NoError(t, err)
	require.Zero(t, card.servingReads)
	require.True(t, remote.GetCachedHealthy())
	require.True(t, remote.ProjectDeviceStatus().SimInserted)
	require.Equal(t, card.liveICCID, db.CurrentICCIDForDevice(remote.ID))

	_, err = p.refreshIdentityAndApplyCardPolicy(local, "startup_post_apply")
	require.NoError(t, err)
	require.Equal(t, 1, modem.servingReads)

	card.liveICCID, card.liveIMSI, card.simInserted = "", "", false
	reads := card.iccidReads
	transition := p.policyTransitionFor(remote.ID)
	transition.Lock()
	p.reconcilePolledSIM(remote)
	transition.Unlock()
	require.Equal(t, reads, card.iccidReads, "an active AKA must defer the background poll")
	require.NotEmpty(t, db.CurrentICCIDForDevice(remote.ID))

	p.reconcilePolledSIM(remote)
	require.Greater(t, card.iccidReads, reads)
	require.Empty(t, db.CurrentICCIDForDevice(remote.ID))
	require.False(t, remote.ProjectDeviceStatus().SimInserted)
	require.Zero(t, card.servingReads, "SIM removal should only require live card reads")
}

func TestTerminalSIMOwnershipProjectsPolicyAndSurvivesWorkerReplacement(t *testing.T) {
	p := NewPool(nil)
	t.Cleanup(p.cancel)
	devCfg := config.DeviceConfig{
		ID: "remote-slot", DeviceBackend: backend.BackendQMI, PhoneMode: PhoneModeCellular,
		DataStrategy: "always", VoWiFiEnabled: true, NetworkEnabled: true,
	}
	policy := cardpolicy.Policy{
		ICCID: "8944000000000000001", PhoneMode: PhoneModeCellular,
		VoWiFiEnabled: true, NetworkEnabled: true, DataStrategy: "always",
	}
	resolver := &stubPolicyResolver{pol: policy}
	p.SetPolicyResolver(resolver)
	require.NoError(t, p.ReserveTerminalSIMDevices([]string{" remote-slot "}))
	active := &workerStatusBackendStub{mode: backend.BackendQMI, opMode: backend.ModeOnline}
	w := &Worker{ID: devCfg.ID, Pool: p, Config: devCfg, Backend: active, stop: make(chan struct{})}
	w.state.Identity.ICCID = policy.ICCID
	require.NoError(t, p.registerWorkerStarting(w))
	require.True(t, w.Config.AirplaneEnabled)
	require.False(t, w.Config.VoWiFiEnabled)
	require.False(t, w.Config.NetworkEnabled)

	result := p.resolveAndApplyPolicy(w, "test")
	require.NoError(t, result.Err)
	require.True(t, result.Applied)
	require.Equal(t, []backend.OperatingMode{backend.ModeRFOff}, active.setOpModeCalls)
	require.Equal(t, policy, resolver.pol)

	require.NotNil(t, p.SetWorkerNetworkPolicy(w.ID, true, "v4", "test"))
	require.NotNil(t, p.SetWorkerVoWiFiPolicy(w.ID, true))
	require.NotNil(t, p.SetWorkerAirplanePolicy(w.ID, false))
	require.True(t, p.UpdateWorkerConfig(w.ID, devCfg, true))
	require.True(t, w.Config.AirplaneEnabled)
	require.False(t, w.Config.VoWiFiEnabled)
	require.False(t, w.Config.NetworkEnabled)
	require.True(t, w.cellularRadioIsSuppressed())

	p.removeWorkerRegistrationIfCurrent(w)
	require.Error(t, p.ReserveTerminalSIMDevices(nil))
	replacement := &Worker{ID: w.ID, Pool: p, Config: devCfg, stop: make(chan struct{})}
	require.NoError(t, p.registerWorkerStarting(replacement))
	require.True(t, replacement.Config.AirplaneEnabled)
	require.False(t, replacement.Config.VoWiFiEnabled)
	require.False(t, replacement.Config.NetworkEnabled)

	unreserved := &Worker{ID: "local-slot", Pool: p, Config: devCfg, stop: make(chan struct{})}
	unreserved.Config.ID = unreserved.ID
	require.NoError(t, p.registerWorkerStarting(unreserved))
	require.False(t, p.IsTerminalSIMReserved(unreserved.ID))
	require.False(t, unreserved.Config.AirplaneEnabled)
	require.True(t, unreserved.Config.VoWiFiEnabled)
	require.True(t, unreserved.Config.NetworkEnabled)
}

func TestTerminalSIMOwnershipBlocksLocalRuntimeEntryPoints(t *testing.T) {
	p := NewPool(nil)
	t.Cleanup(p.cancel)
	const id = "remote-slot"
	require.NoError(t, p.ReserveTerminalSIMDevices([]string{id}))
	w := &Worker{ID: id, Pool: p, stop: make(chan struct{})}
	require.NoError(t, p.registerWorkerStarting(w))
	ctx := context.Background()

	require.ErrorIs(t, p.EnableVoWiFi(id), ErrTerminalSIMReserved)
	_, err := p.prepareVoWiFiStartContext(ctx, id, "", "")
	require.ErrorIs(t, err, ErrTerminalSIMReserved)
	require.False(t, p.scheduleDesiredVoWiFiRecover(id, "test", time.Now()))
	require.ErrorIs(t, p.EnableNativeVoLTE(id), ErrTerminalSIMReserved)
	require.ErrorIs(t, p.SetNativeIMS(ctx, id, true), ErrTerminalSIMReserved)
	_, err = p.prepareModemVoice(ctx, id)
	require.ErrorIs(t, err, ErrTerminalSIMReserved)
	_, err = p.ExecuteATContext(ctx, ATRequest{DeviceID: id, Command: "AT+CFUN=1", Timeout: time.Second})
	require.ErrorIs(t, err, ErrTerminalSIMReserved)
	require.ErrorIs(t, w.StartNetwork(), ErrTerminalSIMReserved)
	_, err = p.GuardTerminalDial(ctx, id, "8944000000000000001")
	require.ErrorIs(t, err, ErrTerminalSIMReserved)
}

func TestTerminalSIMOwnershipRequiresObservedRFOffForRemoteUse(t *testing.T) {
	p := NewPool(nil)
	t.Cleanup(p.cancel)
	_, w, card, request := remoteSIMFixture(t)
	w.Pool = p
	require.NoError(t, p.ReserveTerminalSIMDevices([]string{w.ID}))
	require.NoError(t, p.registerWorkerStarting(w))
	card.response = remoteSIMSuccessResponse()
	ctx := context.Background()

	for _, mode := range []backend.OperatingMode{backend.ModeOnline, backend.ModeLowPower} {
		card.opMode = mode
		_, err := p.ReadRemoteSIMIdentity(ctx, w.ID)
		require.ErrorIs(t, err, ErrRemoteSIMRadioNotOff)
		_, err = p.AuthenticateRemoteSIM(ctx, w.ID, request)
		require.ErrorIs(t, err, ErrRemoteSIMRadioNotOff)
		require.Zero(t, card.challengeOps)
	}
	card.opMode = backend.ModeRFOff
	card.opModeErr = errors.New("operating mode could not be read")
	_, err := p.AuthenticateRemoteSIM(ctx, w.ID, request)
	require.ErrorIs(t, err, ErrRemoteSIMUnavailable)
	require.Zero(t, card.challengeOps)

	card.opModeErr = nil
	_, err = p.ReadRemoteSIMIdentity(ctx, w.ID)
	require.NoError(t, err)
	response, err := p.AuthenticateRemoteSIM(ctx, w.ID, request)
	require.NoError(t, err)
	require.NotEmpty(t, response.RES)
	require.Equal(t, 1, card.challengeOps)

	card.opMode = backend.ModeOnline
	p.restoreRadioDataForSwitchSnapshot(w.ID, w, esimSwitchContext{}, "test", false)
	require.Equal(t, []backend.OperatingMode{backend.ModeRFOff}, card.setOpModeCalls)
}
