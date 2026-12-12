package device

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/internal/vowifihost"
)

type remoteSIMBackendStub struct {
	workerStatusBackendStub
	identity     liveSIMIdentitySnapshot
	identityErr  error
	response     string
	command      string
	app          string
	challengeOps int
	afterAuth    func()
}

func (s *remoteSIMBackendStub) ReadSIMIdentityLive(context.Context) (liveSIMIdentitySnapshot, error) {
	return s.identity, s.identityErr
}

func (s *remoteSIMBackendStub) ResolveSIMAuthAID(_ context.Context, app, fallbackAID string) (string, string, error) {
	s.app = app
	return fallbackAID + "AABB", "test", nil
}

func (s *remoteSIMBackendStub) TransmitAPDU(_ context.Context, _ int, command string) (string, error) {
	s.challengeOps++
	s.command = command
	if s.afterAuth != nil {
		s.afterAuth()
	}
	return s.response, nil
}

func remoteSIMFixture(t *testing.T) (*Pool, *Worker, *remoteSIMBackendStub, terminal.SIMAKARequest) {
	t.Helper()
	sim := &remoteSIMBackendStub{
		workerStatusBackendStub: workerStatusBackendStub{mode: backend.BackendQMI},
		identity: liveSIMIdentitySnapshot{
			ICCID: "8944000000000000001", IMSI: "234150000000001",
		},
	}
	worker := &Worker{ID: "wwan0", Backend: sim, stop: make(chan struct{})}
	p := &Pool{workers: map[string]*Worker{worker.ID: worker}, vowifiHost: vowifihost.NewManager()}
	request := terminal.SIMAKARequest{
		ICCID: sim.identity.ICCID, IMSI: sim.identity.IMSI,
		RAND: bytes.Repeat([]byte{0x12}, 16), AUTN: bytes.Repeat([]byte{0x34}, 16), Preference: "isim_strict",
	}
	return p, worker, sim, request
}

func remoteSIMSuccessResponse() string {
	response := []byte{0xdb, 0x08}
	response = append(response, bytes.Repeat([]byte{0x22}, 8)...)
	response = append(response, bytes.Repeat([]byte{0x33}, 16)...)
	response = append(response, bytes.Repeat([]byte{0x44}, 16)...)
	return hex.EncodeToString(append(response, 0x90, 0x00))
}

func TestRemoteSIMReadAndAuthenticateWithCurrentIdentity(t *testing.T) {
	p, w, card, request := remoteSIMFixture(t)
	card.response = remoteSIMSuccessResponse()
	identity, err := p.ReadRemoteSIMIdentity(context.Background(), w.ID)
	require.NoError(t, err)
	require.Equal(t, terminal.SIMIdentity{ICCID: request.ICCID, IMSI: request.IMSI}, identity)
	result, err := p.AuthenticateRemoteSIM(context.Background(), w.ID, request)
	require.NoError(t, err)
	require.Equal(t, "isim", card.app)
	require.Equal(t, 1, card.challengeOps)
	require.Contains(t, card.command, hex.EncodeToString(request.RAND))
	require.Contains(t, card.command, hex.EncodeToString(request.AUTN))
	require.Equal(t, bytes.Repeat([]byte{0x22}, 8), result.RES)
	require.Equal(t, bytes.Repeat([]byte{0x33}, 16), result.CK)
	require.Equal(t, bytes.Repeat([]byte{0x44}, 16), result.IK)
}

func TestRemoteSIMRejectsWrongIdentityBeforeAKA(t *testing.T) {
	for _, field := range []string{"iccid", "imsi"} {
		t.Run(field, func(t *testing.T) {
			p, w, card, request := remoteSIMFixture(t)
			if field == "iccid" {
				request.ICCID = "8944000000000000002"
			} else {
				request.IMSI = "234150000000002"
			}
			result, err := p.AuthenticateRemoteSIM(context.Background(), w.ID, request)
			require.ErrorIs(t, err, ErrRemoteSIMIdentityChanged)
			require.Empty(t, result)
			require.Zero(t, card.challengeOps)
		})
	}
}

func TestRemoteSIMRejectsWhileLocalPhoneOrCardTransitionIsActive(t *testing.T) {
	for _, scenario := range []string{"local phone", "local startup", "card transition", "MBN operation"} {
		t.Run(scenario, func(t *testing.T) {
			p, w, card, request := remoteSIMFixture(t)
			transition := p.policyTransitionFor(w.ID)
			switch scenario {
			case "local phone":
				w.Config.VoWiFiEnabled = true
			case "local startup":
				p.voWiFiHost().RuntimeStore().BeginStart(w.ID)
			case "card transition":
				transition.Lock()
				defer transition.Unlock()
			case "MBN operation":
				transition.operations.Lock()
				defer transition.operations.Unlock()
			}
			identity, err := p.ReadRemoteSIMIdentity(context.Background(), w.ID)
			require.ErrorIs(t, err, ErrRemoteSIMBusy)
			require.Empty(t, identity)
			result, err := p.AuthenticateRemoteSIM(context.Background(), w.ID, request)
			require.ErrorIs(t, err, ErrRemoteSIMBusy)
			require.Empty(t, result)
			require.Zero(t, card.challengeOps)
		})
	}
}

func TestRemoteSIMDiscardsAKAResultAfterIdentityChanges(t *testing.T) {
	p, w, card, request := remoteSIMFixture(t)
	card.response = remoteSIMSuccessResponse()
	card.afterAuth = func() { card.identity.IMSI = "234150000000002" }
	result, err := p.AuthenticateRemoteSIM(context.Background(), w.ID, request)
	require.ErrorIs(t, err, ErrRemoteSIMIdentityChanged)
	require.Empty(t, result)
	require.Equal(t, 1, card.challengeOps)
}

func TestRemoteSIMReturnsAUTSWithoutSuccessfulAKAFields(t *testing.T) {
	p, w, card, request := remoteSIMFixture(t)
	auts := bytes.Repeat([]byte{0xab}, 14)
	response := append([]byte{0xdc, byte(len(auts))}, auts...)
	card.response = hex.EncodeToString(append(response, 0x90, 0x00))
	result, err := p.AuthenticateRemoteSIM(context.Background(), w.ID, request)
	require.NoError(t, err)
	require.Equal(t, terminal.SIMAKAResult{AUTS: auts}, result)
}

func TestRemoteSIMPreservesExplicitCardRejection(t *testing.T) {
	p, w, card, request := remoteSIMFixture(t)
	card.response = "9862"
	result, err := p.AuthenticateRemoteSIM(context.Background(), w.ID, request)
	require.ErrorIs(t, err, ErrRemoteSIMAuthRejected)
	require.Empty(t, result)
	require.Equal(t, 1, card.challengeOps)
}

func TestRemoteSIMRedactsIdentityReadErrorsAndDiscardsCanceledResults(t *testing.T) {
	p, w, card, request := remoteSIMFixture(t)
	card.identityErr = errors.New("unexpected modem identity content")
	_, err := p.ReadRemoteSIMIdentity(context.Background(), w.ID)
	require.Equal(t, ErrRemoteSIMUnavailable, err)
	card.identityErr = nil
	card.response = remoteSIMSuccessResponse()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	card.afterAuth = cancel
	result, err := p.AuthenticateRemoteSIM(ctx, w.ID, request)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, result)
}
