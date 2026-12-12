package device

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	swusim "github.com/iniwex5/vowifi-go/engine/sim"
	"github.com/iniwex5/vowifi-go/runtimehost/identity"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/terminal"
)

type remoteSIMISIMBackendStub struct {
	*remoteSIMBackendStub
	selected uint16
	onOpen   func()
	onClose  func()
}

func (s *remoteSIMISIMBackendStub) OpenLogicalChannel(ctx context.Context, aid string) (int, error) {
	if s.onOpen != nil {
		s.onOpen()
	}
	return s.remoteSIMBackendStub.OpenLogicalChannel(ctx, aid)
}

func (s *remoteSIMISIMBackendStub) CloseLogicalChannel(ctx context.Context, channel int) error {
	if s.onClose != nil {
		s.onClose()
	}
	return s.remoteSIMBackendStub.CloseLogicalChannel(ctx, channel)
}

func (s *remoteSIMISIMBackendStub) TransmitAPDU(_ context.Context, _ int, commandHex string) (string, error) {
	command, err := hex.DecodeString(commandHex)
	if err != nil || len(command) < 5 {
		return "", errors.New("invalid test command")
	}
	switch command[1] {
	case 0xA4:
		if len(command) != 7 {
			return "", errors.New("invalid test select")
		}
		s.selected = uint16(command[5])<<8 | uint16(command[6])
		return "9000", nil
	case 0xB2:
		if command[2] > 1 {
			return "6A83", nil
		}
		return remoteSIMISIMResponse("sip:alice@example.invalid"), nil
	case 0xB0:
		switch s.selected {
		case 0x6F02:
			return remoteSIMISIMResponse("alice@example.invalid"), nil
		case 0x6F03:
			return remoteSIMISIMResponse("example.invalid"), nil
		}
	}
	return "", errors.New("unexpected test command")
}

func remoteSIMISIMResponse(value string) string {
	return fmt.Sprintf("80%02X%X9000", len(value), value)
}

func remoteSIMISIMFixture(t *testing.T) (*Pool, *Worker, *remoteSIMISIMBackendStub, terminal.SIMIdentity) {
	t.Helper()
	_, w, card, req := remoteSIMFixture(t)
	p := NewPool(nil)
	t.Cleanup(p.cancel)
	require.NoError(t, p.ReserveTerminalSIMDevices([]string{w.ID}))
	card.opMode = backend.ModeRFOff
	isim := &remoteSIMISIMBackendStub{remoteSIMBackendStub: card}
	w.Backend = isim
	w.Pool = p
	require.NoError(t, p.registerWorkerStarting(w))
	return p, w, isim, terminal.SIMIdentity{ICCID: req.ICCID, IMSI: req.IMSI}
}

func TestRemoteSIMISIMIdentityReadsCurrentCardFields(t *testing.T) {
	p, w, card, expected := remoteSIMISIMFixture(t)
	result, err := p.ReadRemoteSIMISIMIdentity(context.Background(), w.ID, expected)
	require.NoError(t, err)
	require.Equal(t, terminal.SIMISIMIdentity{
		IMPI: "alice@example.invalid", IMPU: []string{"sip:alice@example.invalid"}, Domain: "example.invalid",
	}, result)
	require.Equal(t, "isim", card.app)
	require.Equal(t, 1, card.openLogicalChannelCalls)
	require.Equal(t, 1, card.closeLogicalChannelCalls)
}

func TestRemoteSIMISIMIdentityRejectsWrongOrChangedCard(t *testing.T) {
	p, w, card, expected := remoteSIMISIMFixture(t)
	ctx := context.Background()
	wrongCard := terminal.SIMIdentity{ICCID: "8944000000000000002", IMSI: expected.IMSI}
	result, err := p.ReadRemoteSIMISIMIdentity(ctx, w.ID, wrongCard)
	require.ErrorIs(t, err, ErrRemoteSIMIdentityChanged)
	require.Empty(t, result)
	require.Zero(t, card.openLogicalChannelCalls)

	card.onClose = func() { card.identity.IMSI = "234150000000002" }
	result, err = p.ReadRemoteSIMISIMIdentity(ctx, w.ID, expected)
	require.ErrorIs(t, err, ErrRemoteSIMIdentityChanged)
	require.Empty(t, result)
	require.Equal(t, 1, card.closeLogicalChannelCalls)
}

func TestRemoteSIMISIMIdentityCategorizesAndRedactsReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		driver error
		want   error
	}{
		{"absent", backend.ErrSIMAuthApplicationUnavailable, identity.ErrISIMUnavailable},
		{"busy", swusim.ErrAPDUBusy, ErrRemoteSIMBusy},
		{"unknown", errors.New("unexpected SIM response"), ErrRemoteSIMUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, w, card, expected := remoteSIMISIMFixture(t)
			card.openLogicalChannelErr = fmt.Errorf("sensitive modem output: %w", tc.driver)
			result, err := p.ReadRemoteSIMISIMIdentity(context.Background(), w.ID, expected)
			require.Equal(t, tc.want, err)
			require.Empty(t, result)
		})
	}
}

func TestRemoteSIMISIMIdentityKeepsCanceledSlotUntilModemReturns(t *testing.T) {
	p, w, card, expected := remoteSIMISIMFixture(t)
	started := make(chan struct{})
	resume := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	})
	card.onOpen = func() {
		close(started)
		<-resume
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type response struct {
		result terminal.SIMISIMIdentity
		err    error
	}
	returned := make(chan response, 1)
	go func() {
		result, err := p.ReadRemoteSIMISIMIdentity(ctx, w.ID, expected)
		returned <- response{result, err}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("modem did not open logical channel")
	}
	cancel()
	_, err := p.ReadRemoteSIMIdentity(context.Background(), w.ID)
	require.ErrorIs(t, err, ErrRemoteSIMBusy)
	close(resume)
	select {
	case got := <-returned:
		require.ErrorIs(t, got.err, context.Canceled)
		require.Empty(t, got.result)
	case <-time.After(time.Second):
		t.Fatal("canceled request did not return after modem finished")
	}
	_, err = p.ReadRemoteSIMIdentity(context.Background(), w.ID)
	require.NoError(t, err)
}
