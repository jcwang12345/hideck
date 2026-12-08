package voice

import (
	"testing"

	"github.com/iniwex5/vowifi-go/internal/vowifi/voice/callstate"
)

func TestPauseCallsWhileIdlePreservesLiveCall(t *testing.T) {
	agent := &Agent{calls: make(map[string]*Call)}
	call := NewCall(agent, callstate.DirectionInbound, "incoming", "+12025550119")
	if err := call.TransitionChecked(callstate.StateRinging); err != nil {
		t.Fatal(err)
	}
	agent.registerLiveCallLocked(call, false)
	if release, ok := agent.PauseCallsWhileIdle(); ok || release != nil || agent.ActiveCall() != call {
		t.Fatal("maintenance must wait and preserve the ringing call")
	}
	delete(agent.calls, call.CallID())
	agent.activeCall = nil
	release, ok := agent.PauseCallsWhileIdle()
	if !ok || !agent.cannotAddCallLocked() {
		t.Fatal("maintenance must prevent new calls while switching")
	}
	release()
	if agent.cannotAddCallLocked() {
		t.Fatal("new calls should be permitted after the switch")
	}
}
