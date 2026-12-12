package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/iniwex5/vowifi-go/runtimehost/identity"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/terminal"
)

type terminalSIMFixture struct {
	identity      terminal.SIMIdentity
	isimIdentity  terminal.SIMISIMIdentity
	serviceCenter terminal.SIMServiceCenter
	result        terminal.SIMAKAResult
	err           error
	reads         int
	isimReads     int
	smscReads     int
	auths         int
	deviceID      string
	expected      terminal.SIMIdentity
	request       terminal.SIMAKARequest
}

func (f *terminalSIMFixture) ReadRemoteSIMIdentity(_ context.Context, deviceID string) (terminal.SIMIdentity, error) {
	f.reads++
	f.deviceID = deviceID
	return f.identity, f.err
}

func (f *terminalSIMFixture) AuthenticateRemoteSIM(_ context.Context, deviceID string, request terminal.SIMAKARequest) (terminal.SIMAKAResult, error) {
	f.auths++
	f.deviceID = deviceID
	f.request = request
	return f.result, f.err
}

func (f *terminalSIMFixture) ReadRemoteSIMISIMIdentity(_ context.Context, deviceID string, expected terminal.SIMIdentity) (terminal.SIMISIMIdentity, error) {
	f.isimReads++
	f.deviceID = deviceID
	f.expected = expected
	return f.isimIdentity, f.err
}

func (f *terminalSIMFixture) ReadRemoteSIMSMSC(_ context.Context, deviceID string, expected terminal.SIMIdentity) (terminal.SIMServiceCenter, error) {
	f.smscReads++
	f.deviceID, f.expected = deviceID, expected
	return f.serviceCenter, f.err
}

func TestTerminalSIMOnlyServesExportedSlots(t *testing.T) {
	ctx := t.Context()
	fake := &terminalSIMFixture{identity: terminal.SIMIdentity{ICCID: "89860001234567890123", IMSI: "510100123456789"}}
	request := terminal.Request{Operation: terminal.SIMIdentityOperation, DeviceID: "wwan0"}
	response := newTerminalSIMHandler(fake, nil)(ctx, request)
	require.Equal(t, http.StatusForbidden, response.Status)
	require.Zero(t, fake.reads)

	handled := newTerminalSIMHandler(fake, []string{"wwan0"})
	response = handled(ctx, request)
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.Equal(t, "wwan0", fake.deviceID)
	require.JSONEq(t, `{"iccid":"89860001234567890123","imsi":"510100123456789"}`, string(response.Body))

	for _, operation := range []string{terminal.SIMIdentityOperation, terminal.SIMISIMIdentityOperation, terminal.SIMAKAOperation, terminal.SIMSMSCOperation} {
		response = handled(ctx, terminal.Request{Operation: operation, DeviceID: "wwan1"})
		require.Equal(t, http.StatusForbidden, response.Status)
		_, found := terminalRouteByOperation[operation]
		require.False(t, found)
		response = (&Server{}).terminalDeviceHandler()(ctx, terminal.Request{Operation: operation, DeviceID: "wwan0"})
		require.Equal(t, http.StatusForbidden, response.Status)
	}
	require.Equal(t, 1, fake.reads)
	require.Zero(t, fake.isimReads)
	require.Zero(t, fake.smscReads)
	require.Zero(t, fake.auths)
}

func TestTerminalSIMSMSCRequiresCurrentCardSelector(t *testing.T) {
	card := terminal.SIMIdentity{ICCID: "89860001234567890123", IMSI: "510100123456789"}
	fake := &terminalSIMFixture{serviceCenter: terminal.SIMServiceCenter{Address: "+12025550100"}}
	handle := newTerminalSIMHandler(fake, []string{"reader-1"})
	req := terminal.Request{Operation: terminal.SIMSMSCOperation, DeviceID: "reader-1"}
	require.Equal(t, http.StatusBadRequest, handle(t.Context(), req).Status)
	require.Zero(t, fake.smscReads)
	req.Body, _ = json.Marshal(card)
	response := handle(t.Context(), req)
	require.Equal(t, http.StatusOK, response.Status)
	require.Equal(t, card, fake.expected)
	require.JSONEq(t, `{"address":"+12025550100"}`, string(response.Body))
	fake.err = device.ErrRemoteSIMIdentityChanged
	require.Equal(t, http.StatusConflict, handle(t.Context(), req).Status)
	fake.err, fake.serviceCenter.Address = nil, "sip:unexpected.example"
	require.Equal(t, http.StatusBadGateway, handle(t.Context(), req).Status)
}

func TestTerminalSIMDispatcherUsesStartupAllowlist(t *testing.T) {
	cfg := &config.Config{}
	pool := device.NewPool(cfg)
	t.Cleanup(func() { _ = pool.Shutdown() })
	handle := NewTerminalDeviceHandler(cfg, pool, nil, nil, "", "wwan0")
	for _, request := range []terminal.Request{
		{Operation: terminal.SIMIdentityOperation, DeviceID: "wwan0"},
		{Operation: terminal.SIMISIMIdentityOperation, DeviceID: "wwan0", Body: []byte(`{"iccid":"89860001234567890123","imsi":"510100123456789"}`)},
	} {
		response := handle(t.Context(), request)
		require.Equal(t, http.StatusNotFound, response.Status)
		require.JSONEq(t, `{"code":"device_not_found"}`, string(response.Body))

		request.DeviceID = "wwan1"
		response = handle(t.Context(), request)
		require.Equal(t, http.StatusForbidden, response.Status)
	}
}

func TestTerminalSIMISIMIdentityValidatesBindingAndErrors(t *testing.T) {
	const valid = `{"iccid":"89860001234567890123","imsi":"510100123456789"}`
	fake := &terminalSIMFixture{isimIdentity: terminal.SIMISIMIdentity{
		IMPI: "subscriber@ims.example.com", IMPU: []string{"sip:subscriber@ims.example.com"}, Domain: "ims.example.com",
	}}
	handle := newTerminalSIMHandler(fake, []string{"reader-1"})
	request := terminal.Request{Operation: terminal.SIMISIMIdentityOperation, DeviceID: "reader-1"}
	for _, body := range []string{"", `{"imsi":"510100123456789"}`, valid + ` {}`, strings.TrimSuffix(valid, "}") + `,"aid":"00"}`} {
		request.Body = json.RawMessage(body)
		response := handle(t.Context(), request)
		require.Equal(t, http.StatusBadRequest, response.Status)
		require.JSONEq(t, `{"code":"invalid_request"}`, string(response.Body))
	}
	require.Zero(t, fake.isimReads)

	request.Body = json.RawMessage(valid)
	response := handle(t.Context(), request)
	require.Equal(t, http.StatusOK, response.Status)
	require.Equal(t, "reader-1", fake.deviceID)
	require.Equal(t, terminal.SIMIdentity{ICCID: "89860001234567890123", IMSI: "510100123456789"}, fake.expected)
	require.JSONEq(t, `{"impi":"subscriber@ims.example.com","impu":["sip:subscriber@ims.example.com"],"domain":"ims.example.com"}`, string(response.Body))

	fake.err = fmt.Errorf("private hardware detail: %w", identity.ErrISIMUnavailable)
	response = handle(t.Context(), request)
	require.Equal(t, http.StatusUnprocessableEntity, response.Status)
	require.JSONEq(t, `{"code":"isim_unavailable"}`, string(response.Body))

	fake.err = device.ErrRemoteSIMIdentityChanged
	response = handle(t.Context(), request)
	require.Equal(t, http.StatusConflict, response.Status)
	require.JSONEq(t, `{"code":"identity_changed"}`, string(response.Body))

	fake.err = nil
	fake.isimIdentity = terminal.SIMISIMIdentity{}
	response = handle(t.Context(), request)
	require.Equal(t, http.StatusBadGateway, response.Status)
	require.JSONEq(t, `{"code":"invalid_card_response"}`, string(response.Body))
}

func TestTerminalSIMAKAStrictPayloadAndSyncFailure(t *testing.T) {
	ctx := t.Context()
	fake := &terminalSIMFixture{result: terminal.SIMAKAResult{AUTS: bytes.Repeat([]byte{1}, 14)}}
	handled := newTerminalSIMHandler(fake, []string{"wwan0"})
	challenge := terminal.SIMAKARequest{
		ICCID: "89860001234567890123", IMSI: "510100123456789",
		RAND: bytes.Repeat([]byte{2}, 16), AUTN: bytes.Repeat([]byte{3}, 16), Preference: "isim_strict",
	}
	valid, err := json.Marshal(challenge)
	require.NoError(t, err)
	invalid := []string{
		`{"rand":"Ag=="}`,
		strings.TrimSuffix(string(valid), "}") + `,"extra":true}`,
		string(valid) + ` {}`,
		strings.Repeat(" ", maxTerminalSIMBody+1),
	}
	for _, body := range invalid {
		response := handled(ctx, terminal.Request{Operation: terminal.SIMAKAOperation, DeviceID: "wwan0", Body: json.RawMessage(body)})
		require.Equal(t, http.StatusBadRequest, response.Status)
		require.JSONEq(t, `{"code":"invalid_request"}`, string(response.Body))
	}
	require.Zero(t, fake.auths)
	response := handled(ctx, terminal.Request{Operation: terminal.SIMAKAOperation, DeviceID: "wwan0", Body: valid})
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.Equal(t, 1, fake.auths)
	require.Equal(t, challenge, fake.request)
	var result terminal.SIMAKAResult
	require.NoError(t, json.Unmarshal(response.Body, &result))
	require.Equal(t, fake.result, result)
}

func TestTerminalSIMErrorDoesNotReturnHardwareDetails(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{device.ErrRemoteSIMNotFound, http.StatusNotFound, "device_not_found"},
		{device.ErrRemoteSIMIdentityChanged, http.StatusConflict, "identity_changed"},
		{device.ErrRemoteSIMRadioNotOff, http.StatusConflict, "radio_not_off"},
		{device.ErrRemoteSIMBusy, http.StatusConflict, "slot_busy"},
		{device.ErrRemoteSIMUnavailable, http.StatusServiceUnavailable, "device_unavailable"},
		{device.ErrRemoteSIMAuthRejected, http.StatusUnprocessableEntity, "authentication_rejected"},
		{context.DeadlineExceeded, http.StatusGatewayTimeout, "operation_timeout"},
	} {
		fake := &terminalSIMFixture{err: fmt.Errorf("private hardware detail: %w", tc.err)}
		handled := newTerminalSIMHandler(fake, []string{"wwan0"})
		response := handled(ctx, terminal.Request{Operation: terminal.SIMIdentityOperation, DeviceID: "wwan0"})
		require.Equal(t, tc.status, response.Status)
		require.JSONEq(t, fmt.Sprintf(`{"code":%q}`, tc.code), string(response.Body))
	}
}
