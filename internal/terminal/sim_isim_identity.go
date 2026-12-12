package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/identity"
)

const (
	SIMISIMIdentityOperation    = "sim.isim_identity"
	simISIMIdentityTimeout      = 10 * time.Second
	maxSIMISIMIdentityReplySize = 32 * 1024 // accommodates JSON escaping of all 16 records
	maxISIMIdentitySize         = 255
	maxISIMIMPURecords          = 16
)

var ErrInvalidSIMISIMIdentity = errors.New("invalid terminal SIM ISIM identity")

// SIMISIMIdentity contains the fixed set of ISIM fields needed to build an IMS
// registration. The terminal does not expose individual files or APDUs.
type SIMISIMIdentity struct {
	IMPI   string   `json:"impi"`
	IMPU   []string `json:"impu"`
	Domain string   `json:"domain"`
}

func (value SIMISIMIdentity) Validate() error {
	if !validISIMIdentityText(value.IMPI) || len(value.IMPU) == 0 || len(value.IMPU) > maxISIMIMPURecords {
		return ErrInvalidSIMISIMIdentity
	}
	for _, publicID := range value.IMPU {
		if !validISIMIdentityText(publicID) {
			return ErrInvalidSIMISIMIdentity
		}
		scheme, address, ok := strings.Cut(publicID, ":")
		switch strings.ToLower(scheme) {
		case "sip", "sips", "tel":
			if ok && address != "" {
				continue
			}
		}
		return ErrInvalidSIMISIMIdentity
	}
	if value.Domain == "" {
		// Startup falls back to the realm in the first IMPU or IMPI when the
		// optional domain value could not be read from the card.
		if !hasISIMIdentityRealm(value.IMPU[0]) && !hasISIMIdentityRealm(value.IMPI) {
			return ErrInvalidSIMISIMIdentity
		}
	} else if !validISIMDomain(value.Domain) {
		return ErrInvalidSIMISIMIdentity
	}
	return nil
}

func validISIMIdentityText(value string) bool {
	if len(value) == 0 || len(value) > maxISIMIdentitySize || strings.ContainsAny(value, `<>"\`) {
		return false
	}
	for _, c := range value {
		if c <= ' ' || c > '~' {
			return false
		}
	}
	return true
}

func hasISIMIdentityRealm(value string) bool {
	if strings.HasPrefix(strings.ToLower(value), "tel:") {
		return false
	}
	index := strings.LastIndexByte(value, '@')
	if index <= 0 {
		return false
	}
	domain := value[index+1:]
	if end := strings.IndexAny(domain, ";?"); end >= 0 {
		domain = domain[:end]
	}
	return validISIMDomain(domain)
}

func validISIMDomain(domain string) bool {
	domain = strings.TrimSuffix(domain, ".")
	if len(domain) == 0 || len(domain) > 253 {
		return false
	}
	for label := range strings.SplitSeq(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c == '-' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z') {
				return false
			}
		}
	}
	return true
}

// ReadSIMISIMIdentityGeneration requests ISIM fields only for the pinned card
// on the specified authenticated terminal generation.
func (h *Hub) ReadSIMISIMIdentityGeneration(ctx context.Context, deviceKey string, generation uint64, pinned SIMIdentity) (SIMISIMIdentity, error) {
	if generation == 0 {
		return SIMISIMIdentity{}, ErrOffline
	}
	if err := ctx.Err(); err != nil {
		return SIMISIMIdentity{}, err
	}
	if err := pinned.Validate(); err != nil {
		return SIMISIMIdentity{}, err
	}
	body, err := json.Marshal(pinned)
	if err != nil {
		return SIMISIMIdentity{}, ErrInvalidSIMIdentity
	}
	var value SIMISIMIdentity
	if err := h.callSIM(ctx, deviceKey, generation, SIMISIMIdentityOperation, body, &value); err != nil {
		return SIMISIMIdentity{}, err
	}
	if err := ctx.Err(); err != nil {
		return SIMISIMIdentity{}, err
	}
	if err := value.Validate(); err != nil {
		return SIMISIMIdentity{}, err
	}
	return value, nil
}

var _ identity.IMSIdentityProvider = (*SIMAKAProvider)(nil)

// GetISIMIdentity adapts the pinned card for runtimehost startup.
func (p *SIMAKAProvider) GetISIMIdentity() (identity.Identity, error) {
	value, err := p.hub.ReadSIMISIMIdentityGeneration(p.ctx, p.deviceKey, p.generation, p.identity)
	if err != nil {
		var failure *SIMOperationError
		if errors.As(err, &failure) && failure.Status == http.StatusUnprocessableEntity && failure.Code == "isim_unavailable" {
			return identity.Identity{}, errors.Join(identity.ErrISIMUnavailable, err)
		}
		return identity.Identity{}, err
	}
	return identity.Identity{IMPI: value.IMPI, IMPU: value.IMPU, Domain: value.Domain, IMSI: p.identity.IMSI}, nil
}
