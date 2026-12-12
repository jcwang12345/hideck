package modem

import (
	"strings"
	"testing"
	"time"
)

func TestADBAuthLoggingRedactsQueryAndSubmission(t *testing.T) {
	for _, command := range []string{"AT+QADBKEY?", `AT+QADBKEY="test-key"`, " at+qadbkey? "} {
		if strings.Contains(logATCommand(command), "test-key") {
			t.Fatal("key exposed")
		}
		if strings.Contains(logATResponse(command, "test-key\nERROR"), "test-key") {
			t.Fatal("response exposed")
		}
		if strings.Contains(logATResponse(command, "12345678\nOK"), "12345678") {
			t.Fatal("challenge exposed")
		}
	}
	if logATCommand("AT+CLCC") != "AT+CLCC" || logATResponse("AT+CLCC", "ERROR") != "ERROR" {
		t.Fatal("unrelated diagnostics changed")
	}
}

func TestADBAuthRejectedResponseRedactsEcho(t *testing.T) {
	m := newRunningTestManager(t)
	m.port = &timeoutSerialPort{}
	req := commandRequest{cmd: `AT+QADBKEY="test-key"`, timeout: time.Second, silent: true,
		respChan: make(chan string, 1), errChan: make(chan error, 1)}
	go func() {
		m.rxChan <- rxMsg{Data: req.cmd}
		m.rxChan <- rxMsg{Data: "ERROR"}
	}()
	m.handleCommand(req)
	err := <-req.errChan
	if err == nil || strings.Contains(err.Error(), "test-key") || !strings.Contains(err.Error(), "redacted") {
		t.Fatalf("authorization error was not redacted: %v", err)
	}
}

func TestLateADBAuthResponseIsRedactedOutsideOriginalTransaction(t *testing.T) {
	m := newRunningTestManager(t)
	for _, line := range []string{`AT+QADBKEY="test-key"`, "+QADBKEY: 12345678", "12345678"} {
		if got := logATResponse("AT+CSQ", line+" | ERROR"); !strings.Contains(got, "redacted") {
			t.Fatal(got)
		}
		formatted := m.formatURC(line)
		if formatted.Key != "QADBKEY" || len(formatted.Fields) != 0 || !strings.Contains(formatted.Msg, "redacted") {
			t.Fatal("late authorization appeared in URC log", formatted)
		}
	}
}

func TestSIMAPDULoggingRedactsCommandsAndLateResponses(t *testing.T) {
	const payload = "DEADBEEF0123456789"
	for _, operation := range []string{"CGLA", "CSIM"} {
		t.Run(operation, func(t *testing.T) {
			command := "AT+" + operation + `=16,"` + payload + `"`
			response := "+" + operation + ": 16," + payload
			if got := logATCommand(command); got != "AT+"+operation+" [redacted]" {
				t.Fatal("APDU command payload was not redacted")
			}
			for _, active := range []string{command, "AT+CSQ"} {
				if got := logATResponse(active, response+" | ERROR"); strings.Contains(got, payload) || !strings.Contains(got, "redacted") {
					t.Fatal("APDU response payload was not redacted")
				}
			}
			formatted := newRunningTestManager(t).formatURC(response)
			if len(formatted.Fields) != 0 || !strings.Contains(formatted.Msg, "redacted") {
				t.Fatal("late APDU appeared in URC diagnostics")
			}
		})
	}
	if got := logATResponse("AT+CSQ", "+CSQ: 20,99"); got != "+CSQ: 20,99" {
		t.Fatal("ordinary modem diagnostics changed")
	}
}

func TestSIMAPDURejectedResponseDoesNotReturnRawEcho(t *testing.T) {
	const payload = "DEADBEEF0123456789"
	m := newRunningTestManager(t)
	m.port = &timeoutSerialPort{}
	req := commandRequest{cmd: `AT+CGLA=2,18,"` + payload + `"`, timeout: time.Second, silent: true,
		respChan: make(chan string, 1), errChan: make(chan error, 1)}
	go func() {
		m.rxChan <- rxMsg{Data: req.cmd}
		m.rxChan <- rxMsg{Data: "ERROR"}
	}()
	m.handleCommand(req)
	err := <-req.errChan
	if err == nil || strings.Contains(err.Error(), payload) || !strings.Contains(err.Error(), "redacted") {
		t.Fatal("silent APDU error exposed the command echo")
	}
}
