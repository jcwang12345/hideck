package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/iniwex5/vowifi-go/runtimehost/identity"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/terminal"
)

const maxTerminalSIMBody = 1024

type terminalSIMAccess interface {
	ReadRemoteSIMIdentity(context.Context, string) (terminal.SIMIdentity, error)
	ReadRemoteSIMISIMIdentity(context.Context, string, terminal.SIMIdentity) (terminal.SIMISIMIdentity, error)
	ReadRemoteSIMSMSC(context.Context, string, terminal.SIMIdentity) (terminal.SIMServiceCenter, error)
	AuthenticateRemoteSIM(context.Context, string, terminal.SIMAKARequest) (terminal.SIMAKAResult, error)
}

// These operations are dispatched only by the authenticated terminal control
// connection. They do not belong in the HTTP device-route allowlist.
func newTerminalSIMHandler(access terminalSIMAccess, devices []string) terminal.Handler {
	allowed := make(map[string]struct{}, len(devices))
	for _, id := range devices {
		if id != "" {
			allowed[id] = struct{}{}
		}
	}
	return terminalSIMHandler(access, func(id string) bool {
		_, ok := allowed[id]
		return ok
	})
}

func terminalSIMHandler(access terminalSIMAccess, allowed func(string) bool) terminal.Handler {
	return func(ctx context.Context, request terminal.Request) terminal.Reply {
		if !allowed(request.DeviceID) {
			return terminalSIMFailure(http.StatusForbidden, "slot_not_exported")
		}
		if len(request.Body) > maxTerminalSIMBody || request.Query != "" || len(request.Params) != 0 || request.Progress {
			return terminalSIMFailure(http.StatusBadRequest, "invalid_request")
		}
		switch request.Operation {
		case terminal.SIMIdentityOperation:
			if len(request.Body) != 0 {
				return terminalSIMFailure(http.StatusBadRequest, "invalid_request")
			}
			identity, err := access.ReadRemoteSIMIdentity(ctx, request.DeviceID)
			if err != nil {
				return terminalSIMError(err)
			}
			if identity.Validate() != nil {
				return terminalSIMFailure(http.StatusBadGateway, "invalid_card_response")
			}
			return terminalSIMSuccess(identity)
		case terminal.SIMProfileOperation:
			var expected terminal.SIMIdentity
			if !decodeTerminalSIMBody(request.Body, &expected) || expected.Validate() != nil {
				return terminalSIMFailure(http.StatusBadRequest, "invalid_request")
			}
			reader, ok := access.(interface {
				ReadRemoteSIMProfile(context.Context, string, terminal.SIMIdentity) (terminal.SIMProfile, error)
			})
			if !ok {
				return terminalSIMFailure(http.StatusInternalServerError, "internal_error")
			}
			profile, err := reader.ReadRemoteSIMProfile(ctx, request.DeviceID, expected)
			if err != nil {
				return terminalSIMError(err)
			}
			if profile.Validate() != nil {
				return terminalSIMFailure(http.StatusBadGateway, "invalid_card_response")
			}
			return terminalSIMSuccess(profile)
		case terminal.SIMISIMIdentityOperation:
			var expected terminal.SIMIdentity
			if !decodeTerminalSIMBody(request.Body, &expected) || expected.Validate() != nil {
				return terminalSIMFailure(http.StatusBadRequest, "invalid_request")
			}
			result, err := access.ReadRemoteSIMISIMIdentity(ctx, request.DeviceID, expected)
			if errors.Is(err, identity.ErrISIMUnavailable) {
				return terminalSIMFailure(http.StatusUnprocessableEntity, "isim_unavailable")
			}
			if err != nil {
				return terminalSIMError(err)
			}
			if result.Validate() != nil {
				return terminalSIMFailure(http.StatusBadGateway, "invalid_card_response")
			}
			return terminalSIMSuccess(result)
		case terminal.SIMSMSCOperation:
			var expected terminal.SIMIdentity
			if !decodeTerminalSIMBody(request.Body, &expected) || expected.Validate() != nil {
				return terminalSIMFailure(http.StatusBadRequest, "invalid_request")
			}
			center, err := access.ReadRemoteSIMSMSC(ctx, request.DeviceID, expected)
			if err != nil {
				return terminalSIMError(err)
			}
			if center.Validate() != nil {
				return terminalSIMFailure(http.StatusBadGateway, "invalid_card_response")
			}
			return terminalSIMSuccess(center)
		case terminal.SIMAKAOperation:
			var challenge terminal.SIMAKARequest
			if !decodeTerminalSIMBody(request.Body, &challenge) || challenge.Validate() != nil {
				return terminalSIMFailure(http.StatusBadRequest, "invalid_request")
			}
			result, err := access.AuthenticateRemoteSIM(ctx, request.DeviceID, challenge)
			if err != nil {
				return terminalSIMError(err)
			}
			if result.Validate() != nil {
				return terminalSIMFailure(http.StatusBadGateway, "invalid_card_response")
			}
			return terminalSIMSuccess(result)
		default:
			return terminalSIMFailure(http.StatusBadRequest, "invalid_request")
		}
	}
}

func decodeTerminalSIMBody(body []byte, destination any) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	return decoder.Decode(destination) == nil && decoder.Decode(new(json.RawMessage)) == io.EOF
}

func terminalSIMSuccess(value any) terminal.Reply {
	body, err := json.Marshal(value)
	if err != nil {
		return terminalSIMFailure(http.StatusInternalServerError, "internal_error")
	}
	return terminal.Reply{Status: http.StatusOK, Body: body}
}

func terminalSIMFailure(status int, code string) terminal.Reply {
	body, _ := json.Marshal(struct {
		Code string `json:"code"`
	}{Code: code})
	return terminal.Reply{Status: status, Body: body}
}

func terminalSIMError(err error) terminal.Reply {
	switch {
	case errors.Is(err, device.ErrRemoteSIMInvalidRequest):
		return terminalSIMFailure(http.StatusBadRequest, "invalid_request")
	case errors.Is(err, device.ErrRemoteSIMNotFound):
		return terminalSIMFailure(http.StatusNotFound, "device_not_found")
	case errors.Is(err, device.ErrRemoteSIMIdentityChanged):
		return terminalSIMFailure(http.StatusConflict, "identity_changed")
	case errors.Is(err, device.ErrRemoteSIMRadioNotOff):
		return terminalSIMFailure(http.StatusConflict, "radio_not_off")
	case errors.Is(err, device.ErrRemoteSIMBusy):
		return terminalSIMFailure(http.StatusConflict, "slot_busy")
	case errors.Is(err, device.ErrRemoteSIMAuthRejected):
		return terminalSIMFailure(http.StatusUnprocessableEntity, "authentication_rejected")
	case errors.Is(err, context.DeadlineExceeded):
		return terminalSIMFailure(http.StatusGatewayTimeout, "operation_timeout")
	case errors.Is(err, device.ErrRemoteSIMUnavailable), errors.Is(err, context.Canceled):
		return terminalSIMFailure(http.StatusServiceUnavailable, "device_unavailable")
	default:
		return terminalSIMFailure(http.StatusInternalServerError, "internal_error")
	}
}
