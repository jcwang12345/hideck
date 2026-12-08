package volte

import (
	"context"
	"testing"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/stretchr/testify/require"
)

type voiceProxyBackend struct {
	VoiceBackend
	dials, answers int
	incoming       func(voicehost.IncomingCall)
}

func (b *voiceProxyBackend) BeginCall(context.Context, voicehost.BeginCallRequest) (voicehost.CallSnapshot, error) {
	b.dials++
	return voicehost.CallSnapshot{}, nil
}

func (b *voiceProxyBackend) AnswerIncomingCall(context.Context, voicehost.AnswerRequest) (voicehost.AnswerResult, error) {
	b.answers++
	return voicehost.AnswerResult{}, nil
}

func (b *voiceProxyBackend) SubscribeIncomingCalls(handler func(voicehost.IncomingCall)) func() {
	b.incoming = handler
	return func() {}
}

func TestVoiceMuxBlocksUnproxiedCallsAndNativeIncoming(t *testing.T) {
	backend := &voiceProxyBackend{}
	mux := &Mux{Remote: backend, IsRemote: func(string) bool { return true }, VoiceUsesProxy: func(id string) bool { return id == "proxied" }}
	var ringCount int
	defer mux.SubscribeIncomingCalls(func(voicehost.IncomingCall) { ringCount++ })()
	_, err := mux.BeginCall(t.Context(), voicehost.BeginCallRequest{DeviceID: "direct"})
	require.ErrorIs(t, err, ErrVoiceProxyRequired)
	_, err = mux.AnswerIncomingCall(t.Context(), voicehost.AnswerRequest{DeviceID: "direct"})
	require.ErrorIs(t, err, ErrVoiceProxyRequired)
	_, err = mux.AnswerIncomingCall(t.Context(), voicehost.AnswerRequest{DeviceID: "proxied", CallID: "volte-pending"})
	require.ErrorIs(t, err, ErrVoiceProxyRequired)
	backend.incoming(voicehost.IncomingCall{DeviceID: "direct"})
	backend.incoming(voicehost.IncomingCall{DeviceID: "proxied", CallID: "volte-pending"})
	require.Zero(t, ringCount)
	_, err = mux.BeginCall(t.Context(), voicehost.BeginCallRequest{DeviceID: "proxied"})
	require.NoError(t, err)
	_, err = mux.AnswerIncomingCall(t.Context(), voicehost.AnswerRequest{DeviceID: "proxied", CallID: "ims-call"})
	require.NoError(t, err)
	backend.incoming(voicehost.IncomingCall{DeviceID: "proxied", CallID: "ims-call"})
	require.Equal(t, 1, ringCount)
	require.Equal(t, 1, backend.dials)
	require.Equal(t, 1, backend.answers)
}
