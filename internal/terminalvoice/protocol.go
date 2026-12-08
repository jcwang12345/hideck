package terminalvoice

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/terminal"
)

const operation = "business.voice"
const incomingKind = "voice.incoming"
const lifecycleKind = "voice.lifecycle"

type command struct {
	Action string
	CallID string
	Key    string
	SDP    string
	Callee string
	ICCID  string
	Digit  string
	Status int
}

type offer struct {
	Key  string
	Call voicehost.IncomingCall
}

func reply(value any, err error) terminal.Reply {
	if err != nil {
		return terminal.Reply{Status: http.StatusConflict, Body: json.RawMessage(`{"message":"终端电话操作失败"}`)}
	}
	body, err := json.Marshal(value)
	if err != nil {
		return terminal.Reply{Status: http.StatusInternalServerError}
	}
	return terminal.Reply{Status: http.StatusOK, Body: body}
}

func ended(event string) bool {
	return event == "CallEnded" || event == "CallCanceled" || event == "CallFailed"
}

func qualifiedCallID(terminalID, callID string) string {
	for _, prefix := range []string{"modemvoice-", "volte-"} {
		if strings.HasPrefix(callID, prefix) {
			return prefix + terminal.DeviceKey(terminalID, strings.TrimPrefix(callID, prefix))
		}
	}
	return terminal.DeviceKey(terminalID, callID)
}

func localCallID(terminalID, callID string) (string, error) {
	for _, prefix := range []string{"modemvoice-", "volte-", ""} {
		if encoded, ok := strings.CutPrefix(callID, prefix); ok {
			t, id, valid := terminal.ParseDeviceKey(encoded)
			if valid && t == terminalID {
				return prefix + id, nil
			}
		}
	}
	return "", errors.New("invalid terminal call")
}
