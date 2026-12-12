package terminal

import (
	"context"
	"errors"
	"net/http"

	enginesim "github.com/iniwex5/vowifi-go/engine/sim"
)

// SIMAKAProvider binds a runtime session to one subscription and terminal
// generation. The onboard SIM computes AKA for every network challenge.
type SIMAKAProvider struct {
	ctx        context.Context // session lifetime for the context-free engine interface
	hub        *Hub
	deviceKey  string
	identity   SIMIdentity
	generation uint64
}

var (
	_ enginesim.AKAProvider     = (*SIMAKAProvider)(nil)
	_ enginesim.ISIMAKAProvider = (*SIMAKAProvider)(nil)
)

// NewSIMAKAProvider binds an identity to the current terminal connection. If
// the identity was read for a known generation, use NewSIMAKAProviderGeneration.
func (h *Hub) NewSIMAKAProvider(ctx context.Context, deviceKey string, identity SIMIdentity) (*SIMAKAProvider, error) {
	terminalID, _, err := parseSIMDeviceKey(deviceKey)
	if err != nil {
		return nil, err
	}
	return h.NewSIMAKAProviderGeneration(ctx, deviceKey, h.ConnectionGeneration(terminalID), identity)
}

// NewSIMAKAProviderGeneration uses ctx for the lifetime of the runtime session.
// The caller should read identity through the same generation.
func (h *Hub) NewSIMAKAProviderGeneration(ctx context.Context, deviceKey string, generation uint64, identity SIMIdentity) (*SIMAKAProvider, error) {
	terminalID, _, err := parseSIMDeviceKey(deviceKey)
	if err != nil {
		return nil, err
	}
	if err := identity.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if generation == 0 || !h.HasGeneration(terminalID, generation) {
		return nil, ErrOffline
	}
	return &SIMAKAProvider{ctx: ctx, hub: h, deviceKey: deviceKey, identity: identity, generation: generation}, nil
}

func (p *SIMAKAProvider) CalculateAKA(rand16, autn16 []byte) (enginesim.AKAResult, error) {
	return p.CalculateAKAWithPreference(rand16, autn16, "usim")
}

func (p *SIMAKAProvider) CalculateISIMAKA(rand16, autn16 []byte) (enginesim.AKAResult, error) {
	return p.CalculateAKAWithPreference(rand16, autn16, "isim_strict")
}

func (p *SIMAKAProvider) CalculateAKAWithPreference(rand16, autn16 []byte, preference string) (enginesim.AKAResult, error) {
	if err := p.ctx.Err(); err != nil {
		return enginesim.AKAResult{}, err
	}
	result, err := p.hub.authenticateSIM(p.ctx, p.deviceKey, p.generation, SIMAKARequest{
		ICCID:      p.identity.ICCID,
		IMSI:       p.identity.IMSI,
		RAND:       rand16,
		AUTN:       autn16,
		Preference: preference,
	})
	if err != nil {
		return enginesim.AKAResult{}, remoteSIMAKAError(err)
	}
	if err := p.ctx.Err(); err != nil {
		return enginesim.AKAResult{}, err
	}
	if len(result.AUTS) != 0 {
		return enginesim.AKAResult{AUTS: result.AUTS}, enginesim.ErrSyncFailure
	}
	return enginesim.AKAResult{RES: result.RES, CK: result.CK, IK: result.IK}, nil
}

func remoteSIMAKAError(err error) error {
	if errors.Is(err, ErrBusy) {
		return errors.Join(enginesim.ErrAPDUBusy, err)
	}
	var failure *SIMOperationError
	if errors.As(err, &failure) {
		switch {
		case failure.Status == http.StatusConflict && failure.Code == "slot_busy":
			return errors.Join(enginesim.ErrAPDUBusy, err)
		case failure.Status == http.StatusUnprocessableEntity && failure.Code == "authentication_rejected":
			return errors.Join(enginesim.ErrAuthFailure, err)
		}
	}
	return err
}
