package e911

import (
	"errors"

	enginesim "github.com/iniwex5/vowifi-go/engine/sim"
	runtimee911 "github.com/iniwex5/vowifi-go/runtimehost/e911"
)

type StartStage string

const (
	StageRoute           StartStage = "route"
	StageCarrierRequest  StartStage = "carrier_request"
	StageCarrierHTTP     StartStage = "carrier_http"
	StageCarrierResponse StartStage = "carrier_response"
	StageSIMAuth         StartStage = "sim_auth"
	StageChallenge       StartStage = "challenge"
	StageWebsheet        StartStage = "websheet"
)

// StartFailure carries safe diagnostics alongside the internal error. Log the
// fields individually so request URLs and carrier response data stay private.
type StartFailure struct {
	Stage         StartStage
	CarrierStatus int
	Requests      int
	SIMResult     string
	cause         error
}

func (e *StartFailure) Error() string {
	return "E911 start failed at " + string(e.Stage)
}
func (e *StartFailure) Unwrap() error { return e.cause }

type startTrace struct {
	entitlementTraceSink
	failure StartFailure
}

func (t *startTrace) Request(req *runtimee911.HTTPRequest) {
	t.failure.Requests++
	t.failure.Stage = StageCarrierRequest
	t.failure.CarrierStatus = 0
	t.entitlementTraceSink.Request(req)
}

func (t *startTrace) Response(req *runtimee911.HTTPRequest, resp *runtimee911.HTTPResponse) {
	if resp != nil {
		t.failure.CarrierStatus = resp.StatusCode
		t.failure.Stage = StageCarrierResponse
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			t.failure.Stage = StageCarrierHTTP
		}
	}
	t.entitlementTraceSink.Response(req, resp)
}

func (t *startTrace) fail(err error) error {
	failure := t.failure
	failure.cause = err
	return &failure
}

type tracedAKAProvider struct {
	provider enginesim.AKAProvider
	trace    *startTrace
}

func (a tracedAKAProvider) CalculateAKA(rand, autn []byte) (enginesim.AKAResult, error) {
	result, err := a.provider.CalculateAKA(rand, autn)
	a.trace.failure.Stage = StageSIMAuth
	switch {
	case err == nil:
		a.trace.failure.Stage = StageChallenge
		a.trace.failure.SIMResult = "ok"
	case errors.Is(err, enginesim.ErrSyncFailure):
		a.trace.failure.SIMResult = "sync_failure"
	case errors.Is(err, enginesim.ErrAuthFailure):
		a.trace.failure.SIMResult = "auth_failure"
	default:
		a.trace.failure.SIMResult = "error"
	}
	return result, err
}
