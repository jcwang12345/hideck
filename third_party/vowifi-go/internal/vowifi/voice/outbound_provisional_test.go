package voice

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/iniwex5/vowifi-go/internal/vowifi/events"
	"github.com/iniwex5/vowifi-go/internal/vowifi/imscore"
	"github.com/iniwex5/vowifi-go/internal/vowifi/imsendpoint"
	"github.com/iniwex5/vowifi-go/internal/vowifi/voice/callstate"
)

const reliableEarlyMediaSDP = "v=0\r\no=- 2 2 IN IP4 127.0.0.1\r\ns=ims\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 33000 RTP/AVP 104\r\na=rtpmap:104 AMR-WB/16000\r\n"

const reliablePreconditionSDP = reliableEarlyMediaSDP +
	"a=curr:qos local sendrecv\r\n" +
	"a=curr:qos remote sendrecv\r\n" +
	"a=des:qos optional local sendrecv\r\n" +
	"a=des:qos mandatory remote sendrecv\r\n"

type reliableProvisionalRegistrar struct {
	conn                *net.UDPConn
	prack               chan string
	ack                 chan string
	update              chan string
	prackResponsesAfter int
	prackCount          int
	rseq                uint32
	sessionExpires      string
	provisionalExpires  string
	provisionalSDP      string
	separateEarlyMedia  bool
	updateSDP           string
	updateDelay         time.Duration
	rejectFirstUpdate   bool
	offerEarlyUpdate    bool
	earlyUpdateResponse chan string
}

type sipTestResponse struct {
	request string
	remote  *net.UDPAddr
	status  int
	extra   string
	body    string
}

type reliableRegistrarOptions struct {
	prackResponsesAfter       int
	finalSessionExpires       string
	provisionalSessionExpires string
	provisionalSDP            string
	separateEarlyMedia        bool
	updateSDP                 string
	updateDelay               time.Duration
	rejectFirstUpdate         bool
	offerEarlyUpdate          bool
}

type earlyMediaProbe struct {
	call        *Call
	imsMedia    *net.UDPConn
	clientMedia *net.UDPConn
}

type recoveredEarlyDialogCallAPI interface {
	StartPrackRuntimeRetransmission(func())
	StopPrackTimer()
}

var _ recoveredEarlyDialogCallAPI = (*Call)(nil)

type recoveredEarlyDialogGatewayAPI interface {
	HandleClientPrack(string, *sip.Request, sip.ServerTransaction)
}

var _ recoveredEarlyDialogGatewayAPI = (*Gateway)(nil)

func startReliableProvisionalRegistrar(t *testing.T) *reliableProvisionalRegistrar {
	return startReliableProvisionalRegistrarWithOptions(t, reliableRegistrarOptions{prackResponsesAfter: 1})
}

func startReliableProvisionalRegistrarWithOptions(
	t *testing.T,
	options reliableRegistrarOptions,
) *reliableProvisionalRegistrar {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	registrar := &reliableProvisionalRegistrar{
		conn: conn, prack: make(chan string, 4), ack: make(chan string, 4),
		update:              make(chan string, 4),
		prackResponsesAfter: options.prackResponsesAfter,
		rseq:                41,
		sessionExpires:      options.finalSessionExpires,
		provisionalExpires:  options.provisionalSessionExpires,
		provisionalSDP:      options.provisionalSDP,
		separateEarlyMedia:  options.separateEarlyMedia,
		updateSDP:           options.updateSDP,
		updateDelay:         options.updateDelay,
		rejectFirstUpdate:   options.rejectFirstUpdate,
		offerEarlyUpdate:    options.offerEarlyUpdate,
		earlyUpdateResponse: make(chan string, 2),
	}
	t.Cleanup(func() { _ = conn.Close() })
	go registrar.serve()
	return registrar
}

func (r *reliableProvisionalRegistrar) serve() {
	buffer := make([]byte, 64*1024)
	var invite string
	var inviteRemote *net.UDPAddr
	var rejectedUpdateVia string
	var pendingUpdate sipTestResponse
	for {
		n, remote, err := r.conn.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		request := string(buffer[:n])
		switch sipMethodForTest(request) {
		case "INVITE":
			invite, inviteRemote = request, remote
			r.prackCount = 0
			rejectedUpdateVia = ""
			r.writeProvisional(request, remote)
		case "PRACK":
			r.prack <- request
			r.prackCount++
			if r.prackCount < r.prackResponsesAfter {
				continue
			}
			r.writeResponse(sipTestResponse{request: request, remote: remote, status: 200})
			if !r.rejectFirstUpdate && !r.offerEarlyUpdate {
				r.writeFinalInvite(invite, inviteRemote)
			}
		case "ACK":
			r.ack <- request
		case "UPDATE":
			r.update <- request
			if r.rejectFirstUpdate {
				via := voiceTestHeader(request, "Via")
				if rejectedUpdateVia == "" || via == rejectedUpdateVia {
					rejectedUpdateVia = via
					r.writeResponse(sipTestResponse{request: request, remote: remote, status: 491})
					continue
				}
			}
			extra := ""
			if r.updateSDP != "" {
				extra = "Content-Type: application/sdp\r\n"
			}
			if r.offerEarlyUpdate {
				pendingUpdate = sipTestResponse{request: request, remote: remote, status: 200, extra: extra, body: r.updateSDP}
				r.writeEarlyUpdate(invite, inviteRemote, 1001)
				continue
			}
			writeUpdate := func() {
				r.writeResponse(sipTestResponse{
					request: request, remote: remote, status: 200, extra: extra, body: r.updateSDP,
				})
			}
			if r.updateDelay > 0 {
				go func() {
					time.Sleep(r.updateDelay)
					writeUpdate()
				}()
				continue
			}
			writeUpdate()
			if r.rejectFirstUpdate {
				r.writeFinalInvite(invite, inviteRemote)
			}
		case "SIP/2.0":
			if !r.offerEarlyUpdate {
				continue
			}
			switch voiceTestHeader(request, "CSeq") {
			case "1001 UPDATE":
				r.earlyUpdateResponse <- request
				r.writeResponse(pendingUpdate)
				pendingInvite, pendingPeer := invite, inviteRemote
				time.AfterFunc(80*time.Millisecond, func() { r.writeEarlyUpdate(pendingInvite, pendingPeer, 1002) })
			case "1002 UPDATE":
				r.earlyUpdateResponse <- request
				if strings.HasPrefix(request, "SIP/2.0 200 ") {
					r.writeFinalInvite(invite, inviteRemote)
				}
			}
		default:
			r.writeResponse(sipTestResponse{request: request, remote: remote, status: 200})
		}
	}
}

func (r *reliableProvisionalRegistrar) writeEarlyUpdate(invite string, remote *net.UDPAddr, cseq int) {
	contact := fmt.Sprintf("<sip:callee@127.0.0.1:%d>", r.conn.LocalAddr().(*net.UDPAddr).Port)
	request := fmt.Sprintf(
		"UPDATE %s SIP/2.0\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK-early-%d\r\nFrom: <sip:callee@ims.example.com>;tag=early-dialog\r\nTo: %s\r\nCall-ID: %s\r\nCSeq: %d UPDATE\r\nContact: %s\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s",
		voiceHeaderURI(voiceTestHeader(invite, "Contact")), r.conn.LocalAddr(), cseq,
		voiceTestHeader(invite, "From"), voiceTestHeader(invite, "Call-ID"), cseq,
		contact, len(r.updateSDP), r.updateSDP,
	)
	_, _ = r.conn.WriteToUDP([]byte(request), remote)
}

func (r *reliableProvisionalRegistrar) writeProvisional(request string, remote *net.UDPAddr) {
	contact := fmt.Sprintf("<sip:callee@127.0.0.1:%d>", r.conn.LocalAddr().(*net.UDPAddr).Port)
	extra := "To: <sip:callee@ims.example.com>;tag=early-dialog\r\n" +
		"Contact: " + contact + "\r\n" +
		"Record-Route: <sip:edge-one.example;lr>, <sip:edge-two.example;lr>\r\n" +
		fmt.Sprintf("Require: 100rel\r\nRSeq: %d\r\nContent-Type: application/sdp\r\n", r.rseq)
	r.rseq++
	if r.provisionalExpires != "" {
		extra += "Session-Expires: " + r.provisionalExpires + "\r\n"
	}
	if r.separateEarlyMedia {
		extra += "Content-Disposition: early-session\r\n"
	}
	body := r.provisionalSDP
	if body == "" {
		body = reliableEarlyMediaSDP
	}
	r.writeResponse(sipTestResponse{request: request, remote: remote, status: 183, extra: extra, body: body})
}

func (r *reliableProvisionalRegistrar) writeFinalInvite(request string, remote *net.UDPAddr) {
	if request == "" || remote == nil {
		return
	}
	extra := "To: <sip:callee@ims.example.com>;tag=early-dialog\r\n"
	if r.sessionExpires != "" {
		extra += "Session-Expires: " + r.sessionExpires + "\r\n"
	}
	body := ""
	if r.separateEarlyMedia {
		extra += "Content-Type: application/sdp\r\n"
		body = reliableEarlyMediaSDP
	}
	r.writeResponse(sipTestResponse{request: request, remote: remote, status: 200, extra: extra, body: body})
}

func (r *reliableProvisionalRegistrar) writeResponse(cfg sipTestResponse) {
	if sipMethodForTest(cfg.request) == "REGISTER" {
		cfg.extra += "P-Associated-URI: <sip:+15551234567@ims.example.com>\r\n"
		cfg.extra += "Contact: " + voiceTestHeader(cfg.request, "Contact") + "\r\n"
	}
	response := fmt.Sprintf("SIP/2.0 %d %s\r\nVia: %s\r\nCall-ID: %s\r\nCSeq: %s\r\n%sContent-Length: %d\r\n\r\n%s",
		cfg.status, imscore.SIPStatusText(cfg.status), voiceTestHeader(cfg.request, "Via"),
		voiceTestHeader(cfg.request, "Call-ID"), voiceTestHeader(cfg.request, "CSeq"), cfg.extra, len(cfg.body), cfg.body)
	_, _ = r.conn.WriteToUDP([]byte(response), cfg.remote)
}

func sipMethodForTest(request string) string {
	method, _, _ := strings.Cut(request, " ")
	return strings.ToUpper(method)
}

func TestAgentPRACKsReliableProvisionalBeforeFinalInvite(t *testing.T) {
	registrar := startReliableProvisionalRegistrar(t)
	agent := newVoiceTestAgent(t, registrar.conn)
	if err := agent.StartCurrent(); err != nil {
		t.Fatal(err)
	}
	defer agent.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	call, err := agent.dialContext(ctx, "+447942985429", testClientSDP)
	if err != nil {
		t.Fatalf("dialContext: %v", err)
	}
	if call.CallState() != callstate.StateConnected || !call.HasReliableProvisional() {
		t.Fatalf("state=%s reliable=%t", call.CallState(), call.HasReliableProvisional())
	}
	if call.Timers.SessionTimer != nil {
		t.Fatal("call without Session-Expires installed a session timer")
	}
	inviteCSeq := call.voiceDialogSnapshot().inviteCSeq
	assertReliableProvisionalPRACK(t, <-registrar.prack, registrar.conn.LocalAddr().(*net.UDPAddr).Port, inviteCSeq)
	wantACKCSeq := fmt.Sprintf("%d ACK", inviteCSeq)
	if ack := <-registrar.ack; voiceTestHeader(ack, "CSeq") != wantACKCSeq {
		t.Fatalf("ACK CSeq = %q, want %s", voiceTestHeader(ack, "CSeq"), wantACKCSeq)
	}
}

func TestAgentDeclinesSeparateEarlySessionWithoutUpdatingRegularSession(t *testing.T) {
	earlyOffer := strings.NewReplacer("33000", "33001", "AMR-WB/16000", "GSM-HR-08/8000").Replace(reliablePreconditionSDP)
	earlyOffer += "m=video 33002 RTP/AVP 98\r\na=rtpmap:98 H264/90000\r\n"
	registrar := startReliableProvisionalRegistrarWithOptions(t, reliableRegistrarOptions{
		prackResponsesAfter: 1, provisionalSDP: earlyOffer, separateEarlyMedia: true,
	})
	agent := newVoiceTestAgent(t, registrar.conn)
	if err := agent.StartCurrent(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Stop() })

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	call, err := agent.dialContext(ctx, "+447942985429", testClientSDP)
	if err != nil {
		t.Fatalf("dialContext: %v", err)
	}
	select {
	case prack := <-registrar.prack:
		if voiceTestHeader(prack, "Content-Disposition") != "early-session" ||
			voiceTestHeader(prack, "Content-Type") != "application/sdp" ||
			!strings.Contains(prack, "m=audio 0 RTP/AVP 104\r\nm=video 0 RTP/AVP 98\r\n") {
			t.Fatalf("PRACK did not refuse all separate early media streams: %q", prack)
		}
	case <-ctx.Done():
		t.Fatal("no PRACK for separate early media")
	}
	if call.CallState() != callstate.StateConnected || call.remoteSDPValue() != reliableEarlyMediaSDP {
		t.Fatalf("main session did not use the final answer: state=%s SDP=%q", call.CallState(), call.remoteSDPValue())
	}
	select {
	case update := <-registrar.update:
		t.Fatalf("separate early SDP triggered a regular UPDATE: %q", update)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAgentSendsPreconditionUpdateAfterReliableProvisional(t *testing.T) {
	registrar := startReliableProvisionalRegistrarWithOptions(t, reliableRegistrarOptions{
		prackResponsesAfter: 1,
		provisionalSDP:      reliablePreconditionSDP,
		updateSDP:           reliablePreconditionSDP,
	})
	agent := newVoiceTestAgent(t, registrar.conn)
	if err := agent.StartCurrent(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Stop() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	call, err := agent.dialContext(ctx, "+447942985429", "")
	if err != nil {
		t.Fatalf("dialContext: %v", err)
	}
	select {
	case update := <-registrar.update:
		assertPreconditionStatusUpdate(t, update)
	case <-ctx.Done():
		t.Fatal("precondition status UPDATE was not sent")
	}
	if !call.preconditionMetValue() || call.CallState() != callstate.StateConnected {
		t.Fatalf("state=%s precondition_met=%t", call.CallState(), call.preconditionMetValue())
	}
	select {
	case duplicate := <-registrar.update:
		t.Fatalf("duplicate precondition UPDATE: %q", duplicate)
	default:
	}
}

func TestAgentRetriesPreconditionUpdateAfter491BeforeInviteConnects(t *testing.T) {
	registrar := startReliableProvisionalRegistrarWithOptions(t, reliableRegistrarOptions{
		prackResponsesAfter: 1,
		provisionalSDP:      reliablePreconditionSDP,
		updateSDP:           reliablePreconditionSDP,
		rejectFirstUpdate:   true,
	})
	agent := newVoiceTestAgent(t, registrar.conn)
	if err := agent.StartCurrent(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Stop() })

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	started := time.Now()
	call, err := agent.dialContext(ctx, "+447942985429", "")
	if err != nil {
		t.Fatalf("dialContext after UPDATE 491: %v", err)
	}
	if elapsed := time.Since(started); elapsed < 2100*time.Millisecond {
		t.Fatalf("retry did not wait for the originating dialog backoff: %s", elapsed)
	}
	if call.CallState() != callstate.StateConnected || !call.preconditionMetValue() {
		t.Fatalf("state=%s, preconditions met=%v", call.CallState(), call.preconditionMetValue())
	}
	first, second := <-registrar.update, <-registrar.update
	assertPreconditionStatusUpdate(t, second)
	for _, header := range []string{"Call-ID", "From", "To"} {
		if voiceTestHeader(first, header) != voiceTestHeader(second, header) {
			t.Fatalf("retry changed the dialog %s", header)
		}
	}
	for _, header := range []string{"CSeq", "Via"} {
		if voiceTestHeader(first, header) == voiceTestHeader(second, header) {
			t.Fatalf("retry reused the transaction %s", header)
		}
	}
	select {
	case <-registrar.ack:
	case <-ctx.Done():
		t.Fatal("accepted INVITE was not acknowledged")
	}
}

func TestAgentAnswersEarlyUpdateAfterLocalOfferCompletes(t *testing.T) {
	registrar := startReliableProvisionalRegistrarWithOptions(t, reliableRegistrarOptions{
		prackResponsesAfter: 1,
		provisionalSDP:      reliablePreconditionSDP,
		updateSDP:           reliablePreconditionSDP,
		offerEarlyUpdate:    true,
	})
	agent := newVoiceTestAgent(t, registrar.conn)
	if err := agent.StartCurrent(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Stop() })

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	call, err := agent.dialContext(ctx, "+447942985429", "")
	if err != nil {
		t.Fatalf("dial after early UPDATE: %v", err)
	}
	for _, want := range []struct {
		cseq, status string
	}{{"1001 UPDATE", "491"}, {"1002 UPDATE", "200"}} {
		select {
		case response := <-registrar.earlyUpdateResponse:
			if voiceTestHeader(response, "CSeq") != want.cseq || !strings.HasPrefix(response, "SIP/2.0 "+want.status+" ") {
				t.Fatalf("UPDATE response for %s = %q", want.cseq, response)
			}
			if want.status == "200" && (!strings.Contains(response, "Content-Type: application/sdp") ||
				!strings.Contains(response, "a=curr:qos remote sendrecv")) {
				t.Fatalf("early UPDATE 200 has no negotiated SDP: %q", response)
			}
		case <-ctx.Done():
			t.Fatalf("no response for %s", want.cseq)
		}
	}
	if !call.IsConnected() {
		t.Fatalf("state=%s", call.CallState())
	}
	select {
	case <-registrar.ack:
	case <-ctx.Done():
		t.Fatal("accepted INVITE was not acknowledged")
	}
}

func TestPreconditionUpdateDoesNotBlockInvite200(t *testing.T) {
	const updateDelay = 400 * time.Millisecond
	registrar := startReliableProvisionalRegistrarWithOptions(t, reliableRegistrarOptions{
		prackResponsesAfter: 1,
		provisionalSDP:      reliablePreconditionSDP,
		updateSDP:           reliablePreconditionSDP,
		updateDelay:         updateDelay,
	})
	agent := newVoiceTestAgent(t, registrar.conn)
	if err := agent.StartCurrent(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Stop() })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := time.Now()
	call, err := agent.dialContext(ctx, "+447942985429", "")
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("dialContext: %v", err)
	}
	if elapsed >= updateDelay {
		t.Fatalf("INVITE 200 waited for precondition UPDATE: %s", elapsed)
	}
	if call.CallState() != callstate.StateConnected {
		t.Fatalf("state=%s", call.CallState())
	}
	select {
	case ack := <-registrar.ack:
		if !strings.HasSuffix(voiceTestHeader(ack, "CSeq"), " ACK") {
			t.Fatalf("ACK CSeq = %q", voiceTestHeader(ack, "CSeq"))
		}
	case <-ctx.Done():
		t.Fatal("INVITE 200 was not ACKed")
	}
	select {
	case update := <-registrar.update:
		assertPreconditionStatusUpdate(t, update)
	case <-ctx.Done():
		t.Fatal("precondition status UPDATE was not sent")
	}
}

func TestLocalClientOwnsReliableProvisionalPRACK(t *testing.T) {
	clientMedia := listenVoiceUDP(t)
	imsMedia := listenVoiceUDP(t)
	registrar := startReliableProvisionalRegistrarWithOptions(t, reliableRegistrarOptions{
		prackResponsesAfter: 1,
		provisionalSDP:      voiceTestPreconditionSDP("ims", imsMedia.LocalAddr().(*net.UDPAddr).Port, 104),
		updateSDP:           voiceTestPreconditionSDP("ims", imsMedia.LocalAddr().(*net.UDPAddr).Port, 104),
	})
	agent := newVoiceTestAgent(t, registrar.conn)
	if err := agent.StartCurrent(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Stop() })

	inviteTx := newVoiceServerTransaction()
	clientOffer := voiceTestSDP("client", clientMedia.LocalAddr().(*net.UDPAddr).Port, 104)
	invite := mustClientRequest(t, sip.INVITE, "client-100rel", clientOffer, "")
	agent.HandleOutboundInvite(invite, inviteTx)
	provisional := waitVoiceResponse(t, inviteTx, 183)
	if got := requestHeaderValueFromResponse(provisional, "Require"); got != "100rel" {
		t.Fatalf("forwarded Require = %q", got)
	}
	if got := requestHeaderValueFromResponse(provisional, "RSeq"); got != "41" {
		t.Fatalf("forwarded RSeq = %q", got)
	}
	if !isVoiceSDPContentType(requestHeaderValueFromResponse(provisional, "Content-Type")) ||
		len(provisional.Body()) == 0 {
		t.Fatalf("forwarded early media = %q", provisional.Body())
	}
	select {
	case request := <-registrar.prack:
		t.Fatalf("agent sent PRACK before the local client: %q", request)
	default:
	}
	assertEarlyMediaRelayed(t, earlyMediaProbe{
		call: agent.ActiveCall(), imsMedia: imsMedia, clientMedia: clientMedia,
	})

	prackTx := newVoiceServerTransaction()
	prack := mustClientRequest(
		t, sip.PRACK, "client-100rel", "", "RAck: 41 1 INVITE\r\n",
	)
	gateway := NewGateway(agent)
	if err := gateway.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer gateway.Stop()
	gateway.HandleClientPrack(agent.DeviceID(), prack, prackTx)
	waitVoiceResponse(t, prackTx, 200)
	select {
	case request := <-registrar.prack:
		if got := voiceTestHeader(request, "RAck"); got != "41 1 INVITE" {
			t.Fatalf("IMS RAck = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("local PRACK was not forwarded to IMS")
	}
	select {
	case update := <-registrar.update:
		assertPreconditionStatusUpdate(t, update)
	case <-time.After(time.Second):
		t.Fatal("local PRACK did not trigger the IMS precondition UPDATE")
	}
	waitVoiceResponse(t, inviteTx, 200)
}

func voiceTestSDP(name string, port, payloadType int) string {
	return fmt.Sprintf(
		"v=0\r\no=- 2 2 IN IP4 127.0.0.1\r\ns=%s\r\nc=IN IP4 127.0.0.1\r\n"+
			"t=0 0\r\nm=audio %d RTP/AVP %d\r\na=rtpmap:%d AMR-WB/16000\r\n",
		name, port, payloadType, payloadType,
	)
}

func voiceTestPreconditionSDP(name string, port, payloadType int) string {
	return voiceTestSDP(name, port, payloadType) +
		"a=curr:qos local sendrecv\r\n" +
		"a=curr:qos remote sendrecv\r\n" +
		"a=des:qos optional local sendrecv\r\n" +
		"a=des:qos mandatory remote sendrecv\r\n"
}

func assertEarlyMediaRelayed(t *testing.T, probe earlyMediaProbe) {
	t.Helper()
	if probe.call == nil || probe.call.RTPRelay() == nil {
		t.Fatal("early-media RTP relay is unavailable")
	}
	packet := []byte{0x80, 0x68, 0, 1, 0, 0, 0, 1, 0, 0, 0, 2, 0x55}
	destination := &net.UDPAddr{
		IP: net.IPv4(127, 0, 0, 1), Port: probe.call.RTPRelay().IMSPort(),
	}
	if _, err := probe.imsMedia.WriteToUDP(packet, destination); err != nil {
		t.Fatal(err)
	}
	if err := probe.clientMedia.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	received := make([]byte, len(packet))
	n, _, err := probe.clientMedia.ReadFromUDP(received)
	if err != nil {
		t.Fatalf("early media was not relayed before final response: %v", err)
	}
	if string(received[:n]) != string(packet) {
		t.Fatalf("relayed early media = %x, want %x", received[:n], packet)
	}
}

func requestHeaderValueFromResponse(response *sip.Response, name string) string {
	if response == nil {
		return ""
	}
	header := response.GetHeader(name)
	if header == nil {
		return ""
	}
	return strings.TrimSpace(header.Value())
}

func TestAgentEmitsRingingAfterRecoveredProvisionalTransition(t *testing.T) {
	agent := NewAgent("device-ringing", nil, nil)
	call := NewCall(agent, callstate.DirectionOutbound, "call-ringing", "43430")
	t.Cleanup(call.Cancel)
	if err := call.TransitionChecked(callstate.StateCalling); err != nil {
		t.Fatal(err)
	}
	agent.mu.Lock()
	agent.calls[call.CallID()] = call
	agent.mu.Unlock()
	ringing := make(chan events.Event, 1)
	agent.SetNotifier(func(event events.Event) { ringing <- event })
	if err := agent.handleOutboundProvisional(context.Background(), call, imscore.SIPResponse{
		StatusCode: 180,
		Reason:     "Ringing",
	}); err != nil {
		t.Fatal(err)
	}
	if call.CallState() != callstate.StateRinging {
		t.Fatalf("state=%s, want Alerting", call.CallState())
	}
	select {
	case event := <-ringing:
		if event.Type() != "CallRinging" {
			t.Fatalf("event=%s, want CallRinging", event.Type())
		}
	case <-time.After(time.Second):
		t.Fatal("180 response did not emit ringing event")
	}
}

func TestAgentRetransmitsPRACKWithOriginalTransaction(t *testing.T) {
	registrar := startReliableProvisionalRegistrarWithOptions(t, reliableRegistrarOptions{
		prackResponsesAfter: 2, finalSessionExpires: "120;refresher=uac",
	})
	agent := newVoiceTestAgent(t, registrar.conn)
	if err := agent.StartCurrent(); err != nil {
		t.Fatal(err)
	}
	defer agent.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	call, err := agent.dialContext(ctx, "+447942985429", testClientSDP)
	if err != nil {
		t.Fatalf("dialContext: %v", err)
	}
	first, second := <-registrar.prack, <-registrar.prack
	for _, name := range []string{"Via", "Call-ID", "CSeq", "RAck"} {
		if voiceTestHeader(first, name) != voiceTestHeader(second, name) {
			t.Fatalf("retransmitted PRACK %s changed: %q / %q", name, first, second)
		}
	}
	if call.voiceSessionExpires() != 120*time.Second || call.Timers.SessionTimer == nil {
		t.Fatalf("negotiated session timer = %s, timer=%v", call.voiceSessionExpires(), call.Timers.SessionTimer)
	}
	if call.prackTimer != nil {
		t.Fatal("PRACK timer remains active after final response")
	}
}

func TestAgentRetainsSessionExpiryFromReliableProvisional(t *testing.T) {
	registrar := startReliableProvisionalRegistrarWithOptions(t, reliableRegistrarOptions{
		prackResponsesAfter: 1, provisionalSessionExpires: "180;refresher=uac",
	})
	agent := newVoiceTestAgent(t, registrar.conn)
	if err := agent.StartCurrent(); err != nil {
		t.Fatal(err)
	}
	defer agent.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	call, err := agent.dialContext(ctx, "+447942985429", testClientSDP)
	if err != nil {
		t.Fatalf("dialContext: %v", err)
	}
	if call.voiceSessionExpires() != 180*time.Second || call.Timers.SessionTimer == nil {
		t.Fatalf("provisional session timer = %s, timer=%v", call.voiceSessionExpires(), call.Timers.SessionTimer)
	}
}

func TestPRACKResponseEventStopsCompatibilityTimer(t *testing.T) {
	agent := NewAgent("device-prack-event", nil, nil)
	call := NewCall(agent, callstate.DirectionOutbound, "prack-event", "43430")
	t.Cleanup(call.Cancel)
	agent.mu.Lock()
	agent.calls[call.CallID()] = call
	agent.activeCall = call
	agent.mu.Unlock()
	call.StartPrackRuntimeRetransmission(func() {})
	response := sip.NewResponse(200, "OK")
	response.AppendHeader(sip.NewHeader("Call-ID", call.CallID()))
	response.AppendHeader(&sip.CSeqHeader{SeqNo: 2, MethodName: sip.PRACK})
	agent.handleIMSEvent(imsendpoint.Event{
		Kind: "response", CallID: call.CallID(), CSeqMethod: "PRACK", Response: response,
	})
	call.mu.RLock()
	timer, retry := call.prackTimer, call.prackRetransmit
	call.mu.RUnlock()
	if timer != nil || retry != nil {
		t.Fatalf("PRACK runtime remains active: timer=%v retry=%v", timer, retry != nil)
	}
}

func TestPrackRuntimeRetransmissionStopsBeforeNextBackoff(t *testing.T) {
	call := NewCall(nil, callstate.DirectionOutbound, "prack-timer", "43430")
	t.Cleanup(call.Cancel)
	retries := make(chan struct{}, 2)
	call.startPrackRuntimeRetransmission(time.Millisecond, func() { retries <- struct{}{} })
	select {
	case <-retries:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("PRACK retry did not run")
	}
	call.StopPrackTimer()
	select {
	case <-retries:
		t.Fatal("PRACK retry ran after StopPrackTimer")
	case <-time.After(5 * time.Millisecond):
	}
}

func assertReliableProvisionalPRACK(t *testing.T, request string, registrarPort, inviteCSeq int) {
	t.Helper()
	wantTarget := fmt.Sprintf("PRACK sip:callee@127.0.0.1:%d SIP/2.0", registrarPort)
	if !strings.HasPrefix(request, wantTarget) {
		t.Fatalf("PRACK target = %q", strings.Split(request, "\r\n")[0])
	}
	if got := voiceTestHeader(request, "RAck"); got != fmt.Sprintf("41 %d INVITE", inviteCSeq) {
		t.Fatalf("RAck = %q", got)
	}
	if got := voiceTestHeader(request, "CSeq"); got != fmt.Sprintf("%d PRACK", inviteCSeq+1) {
		t.Fatalf("PRACK CSeq = %q", got)
	}
	if got := voiceTestHeader(request, "To"); !strings.Contains(got, "tag=early-dialog") {
		t.Fatalf("PRACK To = %q", got)
	}
	first := strings.Index(request, "Route: <sip:edge-two.example;lr>")
	second := strings.Index(request, "Route: <sip:edge-one.example;lr>")
	if first < 0 || second < first {
		t.Fatalf("PRACK route set is not reversed: %q", request)
	}
}

func assertPreconditionStatusUpdate(t *testing.T, request string) {
	t.Helper()
	if got := voiceTestHeader(request, "Content-Type"); got != "application/sdp" {
		t.Fatalf("UPDATE Content-Type = %q", got)
	}
	for _, want := range []string{
		"m=audio ", "RTP/AVP 104", "a=curr:qos local sendrecv", "a=curr:qos remote sendrecv",
	} {
		if !strings.Contains(request, want) {
			t.Fatalf("precondition UPDATE missing %q: %q", want, request)
		}
	}
	if strings.Contains(request, "a=rtpmap:110") || strings.Contains(request, "a=curr:qos remote none") {
		t.Fatalf("precondition UPDATE kept an unselected codec or stale QoS: %q", request)
	}
	if !strings.HasSuffix(voiceTestHeader(request, "CSeq"), " UPDATE") {
		t.Fatalf("UPDATE CSeq = %q", voiceTestHeader(request, "CSeq"))
	}
}
