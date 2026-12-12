package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	SIMIdentityOperation = "sim.identity"
	SIMSlotsOperation    = "sim.slots"
	SIMProfileOperation  = "sim.profile"
	SIMAKAOperation      = "sim.aka"
	SIMSMSCOperation     = "sim.smsc"
	simIdentityTimeout   = 5 * time.Second
	simProfileTimeout    = 10 * time.Second
	simAKATimeout        = 15 * time.Second
	simSMSCTimeout       = 12 * time.Second
	maxSIMReplySize      = 512
)

// SIMProfile describes the live card's home network, read on the same
// authenticated terminal connection as the card identity.
type SIMProfile struct {
	SIMIdentity
	MCC string `json:"mcc"`
	MNC string `json:"mnc"`
}

func (profile SIMProfile) Validate() error {
	if profile.SIMIdentity.Validate() != nil || !validSIMDigits(profile.MCC, 3, 3, false) ||
		!validSIMDigits(profile.MNC, 2, 3, false) || !strings.HasPrefix(profile.IMSI, profile.MCC+profile.MNC) {
		return ErrInvalidSIMIdentity
	}
	return nil
}

// SIMSlots returns the card-only device IDs explicitly exported by a terminal.
// No card or modem reads are needed to obtain this list.
func (h *Hub) SIMSlots(ctx context.Context, terminalID string, generation uint64) ([]string, error) {
	if generation == 0 {
		return nil, ErrOffline
	}
	reply, err := h.CallGeneration(ctx, terminalID, generation, Request{Operation: SIMSlotsOperation})
	if err != nil {
		return nil, err
	}
	if !h.HasGeneration(terminalID, generation) {
		return nil, ErrOffline
	}
	if reply.Status != http.StatusOK {
		return nil, &SIMOperationError{Status: reply.Status}
	}
	var slots []string
	if err := decodeSIMReply(reply.Body, &slots, 64<<10); err != nil || len(slots) > 128 {
		return nil, ErrInvalidSIMReply
	}
	seen := make(map[string]bool, len(slots))
	for _, slot := range slots {
		_, _, err := parseSIMDeviceKey(DeviceKey(terminalID, slot))
		if err != nil || seen[slot] {
			return nil, ErrInvalidSIMReply
		}
		seen[slot] = true
	}
	return slots, nil
}

func (h *Hub) ReadSIMProfile(ctx context.Context, deviceKey string, generation uint64, expected SIMIdentity) (SIMProfile, error) {
	if generation == 0 {
		return SIMProfile{}, ErrOffline
	}
	if err := expected.Validate(); err != nil {
		return SIMProfile{}, err
	}
	body, err := json.Marshal(expected)
	if err != nil {
		return SIMProfile{}, err
	}
	var profile SIMProfile
	if err := h.callSIM(ctx, deviceKey, generation, SIMProfileOperation, body, &profile); err != nil {
		return SIMProfile{}, err
	}
	if err := profile.Validate(); err != nil {
		return SIMProfile{}, err
	}
	return profile, nil
}

var (
	ErrInvalidSIMDeviceKey  = errors.New("invalid terminal SIM device key")
	ErrInvalidSIMIdentity   = errors.New("invalid terminal SIM identity")
	ErrInvalidSIMAKARequest = errors.New("invalid terminal SIM AKA request")
	ErrInvalidSIMAKAResult  = errors.New("invalid terminal SIM AKA result")
	ErrInvalidSIMReply      = errors.New("invalid terminal SIM operation reply")
)

// SIMIdentity identifies the active subscription in a terminal device.
type SIMIdentity struct {
	ICCID string `json:"iccid"`
	IMSI  string `json:"imsi"`
}

func (identity SIMIdentity) Validate() error {
	// Keep the terminal's ICCID representation intact. The hardware can return
	// hexadecimal digits and padding, which the device layer compares canonically.
	if !validSIMDigits(identity.ICCID, 10, 32, true) || !validSIMDigits(identity.IMSI, 5, 15, false) {
		return ErrInvalidSIMIdentity
	}
	return nil
}

type SIMServiceCenter struct {
	Address string `json:"address"`
}

func (center SIMServiceCenter) Validate() error {
	address := center.Address
	if address == "" {
		return nil
	}
	if address[0] == '+' {
		address = address[1:]
	}
	if !validSIMDigits(address, 1, 15, false) {
		return ErrInvalidSIMReply
	}
	return nil
}

// ReadSIMSMSC reads the active card's SMSC through its pinned connection.
func (h *Hub) ReadSIMSMSC(ctx context.Context, deviceKey string, generation uint64, expected SIMIdentity) (SIMServiceCenter, error) {
	if generation == 0 {
		return SIMServiceCenter{}, ErrOffline
	}
	if err := expected.Validate(); err != nil {
		return SIMServiceCenter{}, err
	}
	body, err := json.Marshal(expected)
	if err != nil {
		return SIMServiceCenter{}, err
	}
	var center SIMServiceCenter
	if err := h.callSIM(ctx, deviceKey, generation, SIMSMSCOperation, body, &center); err != nil {
		return SIMServiceCenter{}, err
	}
	if err := center.Validate(); err != nil {
		return SIMServiceCenter{}, err
	}
	return center, nil
}

// SIMAKARequest binds the carrier's challenge to the active subscription.
type SIMAKARequest struct {
	ICCID      string `json:"iccid"`
	IMSI       string `json:"imsi"`
	RAND       []byte `json:"rand"`
	AUTN       []byte `json:"autn"`
	Preference string `json:"preference,omitempty"`
}

func (request SIMAKARequest) Validate() error {
	if (SIMIdentity{ICCID: request.ICCID, IMSI: request.IMSI}).Validate() != nil || len(request.RAND) != 16 || len(request.AUTN) != 16 {
		return ErrInvalidSIMAKARequest
	}
	switch request.Preference {
	case "", "usim", "usim_strict", "isim", "isim_strict", "auto":
		return nil
	default:
		return ErrInvalidSIMAKARequest
	}
}

// SIMAKAResult is either the AKA response with both session keys or the
// resynchronization token. Both forms are delivered as successful wire replies.
type SIMAKAResult struct {
	RES  []byte `json:"res,omitempty"`
	CK   []byte `json:"ck,omitempty"`
	IK   []byte `json:"ik,omitempty"`
	AUTS []byte `json:"auts,omitempty"`
}

func (result SIMAKAResult) Validate() error {
	if len(result.AUTS) != 0 {
		if len(result.AUTS) == 14 && len(result.RES) == 0 && len(result.CK) == 0 && len(result.IK) == 0 {
			return nil
		}
	} else if len(result.RES) >= 4 && len(result.RES) <= 16 && len(result.CK) == 16 && len(result.IK) == 16 {
		return nil
	}
	return ErrInvalidSIMAKAResult
}

func validSIMDigits(value string, minLength, maxLength int, hexadecimal bool) bool {
	if len(value) < minLength || len(value) > maxLength {
		return false
	}
	for _, digit := range value {
		if digit >= '0' && digit <= '9' {
			continue
		}
		if hexadecimal && (digit >= 'a' && digit <= 'f' || digit >= 'A' && digit <= 'F') {
			continue
		}
		return false
	}
	return true
}

// SIMOperationError reports the terminal status and, if recognized for that
// status, a stable code. Free-form reply text never leaves the transport.
type SIMOperationError struct {
	Status int
	Code   string
}

func (err *SIMOperationError) Error() string {
	return fmt.Sprintf("terminal SIM operation returned HTTP %d", err.Status)
}

func (h *Hub) ReadSIMIdentity(ctx context.Context, deviceKey string) (SIMIdentity, error) {
	return h.readSIMIdentity(ctx, deviceKey, 0)
}

// ReadSIMIdentityGeneration reads the card only through the specified
// authenticated terminal connection.
func (h *Hub) ReadSIMIdentityGeneration(ctx context.Context, deviceKey string, generation uint64) (SIMIdentity, error) {
	if generation == 0 {
		return SIMIdentity{}, ErrOffline
	}
	return h.readSIMIdentity(ctx, deviceKey, generation)
}

func (h *Hub) readSIMIdentity(ctx context.Context, deviceKey string, generation uint64) (SIMIdentity, error) {
	var identity SIMIdentity
	if err := h.callSIM(ctx, deviceKey, generation, SIMIdentityOperation, nil, &identity); err != nil {
		return SIMIdentity{}, err
	}
	if err := identity.Validate(); err != nil {
		return SIMIdentity{}, err
	}
	return identity, nil
}

func (h *Hub) AuthenticateSIM(ctx context.Context, deviceKey string, request SIMAKARequest) (SIMAKAResult, error) {
	return h.authenticateSIM(ctx, deviceKey, 0, request)
}

func (h *Hub) authenticateSIM(ctx context.Context, deviceKey string, generation uint64, request SIMAKARequest) (SIMAKAResult, error) {
	if err := request.Validate(); err != nil {
		return SIMAKAResult{}, err
	}
	body, err := json.Marshal(request)
	if err != nil {
		return SIMAKAResult{}, ErrInvalidSIMAKARequest
	}
	var result SIMAKAResult
	if err := h.callSIM(ctx, deviceKey, generation, SIMAKAOperation, body, &result); err != nil {
		return SIMAKAResult{}, err
	}
	if err := result.Validate(); err != nil {
		return SIMAKAResult{}, err
	}
	return result, nil
}

func parseSIMDeviceKey(deviceKey string) (terminalID, localID string, err error) {
	terminalID, localID, ok := ParseDeviceKey(deviceKey)
	if !ok || localID == "." || localID == ".." {
		return "", "", ErrInvalidSIMDeviceKey
	}
	return terminalID, localID, nil
}

func (h *Hub) callSIM(ctx context.Context, deviceKey string, generation uint64, operation string, body json.RawMessage, payload any) error {
	terminalID, localID, err := parseSIMDeviceKey(deviceKey)
	if err != nil {
		return err
	}
	reply, err := h.CallGeneration(ctx, terminalID, generation, Request{Operation: operation, DeviceID: localID, Body: body})
	if err != nil {
		return err
	}
	if generation != 0 && !h.HasGeneration(terminalID, generation) {
		return ErrOffline
	}
	if reply.Status != http.StatusOK {
		failure := &SIMOperationError{Status: reply.Status}
		var body struct {
			Code string `json:"code"`
		}
		if decodeSIMReply(reply.Body, &body, maxSIMReplySize) == nil && validSIMErrorCode(operation, reply.Status, body.Code) {
			failure.Code = body.Code
		}
		return failure
	}
	maxReplySize := maxSIMReplySize
	if operation == SIMISIMIdentityOperation {
		maxReplySize = maxSIMISIMIdentityReplySize
	}
	return decodeSIMReply(reply.Body, payload, maxReplySize)
}

func decodeSIMReply(body []byte, payload any, maxSize int) error {
	if len(body) > maxSize {
		return ErrInvalidSIMReply
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(payload); err != nil || decoder.Decode(new(any)) != io.EOF {
		return ErrInvalidSIMReply
	}
	return nil
}

func validSIMErrorCode(operation string, status int, code string) bool {
	switch status {
	case http.StatusBadRequest:
		return code == "invalid_request"
	case http.StatusForbidden:
		return code == "slot_not_exported"
	case http.StatusNotFound:
		return code == "device_not_found"
	case http.StatusConflict:
		return code == "identity_changed" || code == "radio_not_off" || code == "slot_busy"
	case http.StatusUnprocessableEntity:
		return (operation == SIMAKAOperation && code == "authentication_rejected") ||
			(operation == SIMISIMIdentityOperation && code == "isim_unavailable")
	case http.StatusInternalServerError:
		return code == "internal_error"
	case http.StatusBadGateway:
		return code == "invalid_card_response"
	case http.StatusServiceUnavailable:
		return code == "device_unavailable"
	case http.StatusGatewayTimeout:
		return code == "operation_timeout"
	default:
		return false
	}
}
