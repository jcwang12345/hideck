package voice

import (
	"context"
	"errors"
	"net"
	"strings"

	"github.com/emiago/sipgo/sip"
	"github.com/iniwex5/vowifi-go/internal/vowifi/imscore"
	"github.com/iniwex5/vowifi-go/internal/vowifi/imsdialog"
	"github.com/iniwex5/vowifi-go/internal/vowifi/imsendpoint"
)

type serverInviteAnswer struct {
	status int
	reason string
	sdp    string
}

func (a *Agent) answerStoredServerInvite(call *Call, sdp string) (bool, error) {
	return a.answerStoredServerInviteResult(call, serverInviteAnswer{
		status: 200, reason: "OK", sdp: sdp,
	})
}

func (a *Agent) answerStoredServerInviteResult(
	call *Call,
	answer serverInviteAnswer,
) (bool, error) {
	if a == nil || a.dialog == nil || call == nil {
		return false, errors.New("voice: dialog controller is unavailable")
	}
	invite, request := call.serverInviteContext()
	if invite == nil || request == nil {
		return false, nil
	}
	registration := a.dialog.Context()
	contact := registration.CachedContactHdr
	if contact == nil {
		return true, errors.New("voice: inbound answer Contact is unavailable")
	}
	response := call.BuildResponseWithSDP(answer.status, answer.reason, []byte(answer.sdp))
	setInboundResponseRegistrationHeaders(response, registration, request, a.localIP())
	if expires := formatSessionExpiresHeader(call); expires != "" {
		response.AppendHeader(sip.NewHeader("Session-Expires", expires))
	}
	dialog, err := a.dialog.AnswerServerInvite(
		context.Background(), a.deviceID, invite,
		imsendpoint.ServerInviteAnswerOptions{Response: response, Contact: contact.Clone()},
	)
	if err != nil {
		return true, err
	}
	return true, call.storeDialogHandle(dialog)
}

func (a *Agent) rejectStoredServerInvite(call *Call, statusCode int) (bool, error) {
	return a.rejectStoredServerInviteWithReason(call, statusCode, imscore.SIPStatusText(statusCode))
}

func (a *Agent) rejectStoredServerInviteWithReason(
	call *Call,
	statusCode int,
	reason string,
) (bool, error) {
	if a == nil || a.dialog == nil || call == nil {
		return false, errors.New("voice: dialog controller is unavailable")
	}
	invite, request := call.serverInviteContext()
	if invite == nil || request == nil {
		return false, nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = strings.TrimSpace(imscore.SIPStatusText(statusCode))
	}
	response := call.BuildResponse(statusCode, reason)
	if statusCode >= 180 && statusCode < 200 {
		setInboundResponseRegistrationHeaders(response, a.dialog.Context(), request, a.localIP())
	}
	if statusCode == 180 && call.waitingIndication {
		response.AppendHeader(sip.NewHeader("Alert-Info", "<urn:alert:service:call-waiting>"))
	}
	if statusCode == 480 && call.waitingIndication {
		response.AppendHeader(sip.NewHeader("Reason", `Q.850;cause=19;text="User alerting, no answer"`))
	}
	err := a.dialog.RejectServerInvite(
		context.Background(), a.deviceID, invite,
		imsendpoint.ServerInviteRejectOptions{Response: response, Code: statusCode, Reason: reason},
	)
	return true, err
}

func setInboundResponseRegistrationHeaders(response *sip.Response, registration imsdialog.Context, invite *sip.Request, localIP string) {
	if accessNetwork := registration.CachedPANIHdr; accessNetwork != nil {
		response.AppendHeader(sip.HeaderClone(accessNetwork))
	}
	registered := registration.CachedContactHdr
	if registered == nil || registered.Address.Host == "" || registered.Address.Wildcard {
		return
	}
	contact := registered.Clone()
	useInboundContactBinding(contact, registration, invite, localIP)
	if contact.Params == nil {
		contact.Params = sip.NewParams()
	}
	for _, parameter := range []string{"+sip.instance", "reg-id", "expires"} {
		contact.Params.Remove(parameter)
	}
	contact.Params.Add("audio", "")
	for response.RemoveHeader("Contact") {
	}
	response.AppendHeader(contact)
}

func useInboundContactBinding(contact *sip.ContactHeader, registration imsdialog.Context, invite *sip.Request, localIP string) {
	if invite == nil || registration.LocalPortS == 0 || registration.ContactID == "" {
		return
	}
	target := invite.Recipient
	local := net.ParseIP(strings.Trim(localIP, "[]"))
	if local == nil || !local.Equal(net.ParseIP(strings.Trim(target.Host, "[]"))) || target.Port != registration.LocalPortS {
		return
	}
	// An INVITE addressed to our registered listening socket has a proven
	// return route for ACK and BYE. Keep those requests on the same binding.
	contact.Address = sip.Uri{Scheme: target.Scheme, User: registration.ContactID, Host: target.Host, Port: target.Port}
	if transport := strings.ToLower(strings.TrimSpace(registration.Transport)); transport != "" {
		contact.Address.UriParams = sip.NewParams()
		contact.Address.UriParams.Add("transport", transport)
	}
}
