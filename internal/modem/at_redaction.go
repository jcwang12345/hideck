package modem

import "strings"

func isADBAuthCommand(command string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(command)), "AT+QADBKEY")
}

func logATCommand(command string) string {
	if isADBAuthCommand(command) {
		return "AT+QADBKEY [redacted]"
	}
	if name := apduATCommandName(command); name != "" {
		return name + " [redacted]"
	}
	return command
}

func logATResponse(command, response string) string {
	if isADBAuthCommand(command) || hasADBAuthResponse(response) {
		return "[ADB authorization redacted]"
	}
	if apduATCommandName(command) != "" || hasAPDUATResponse(response) {
		return "[SIM APDU exchange redacted]"
	}
	return response
}

func apduATCommandName(command string) string {
	name, _, _ := strings.Cut(command, "=")
	switch name = strings.ToUpper(strings.TrimSpace(name)); name {
	case "AT+CGLA", "AT+CSIM":
		return name
	default:
		return ""
	}
}

// Framed APDU replies and command echoes can arrive after the original AT
// request has timed out and become part of another request's diagnostics.
func hasAPDUATResponse(response string) bool {
	for _, line := range strings.FieldsFunc(response, func(r rune) bool { return r == '\n' || r == '|' }) {
		line = strings.ToUpper(strings.TrimSpace(line))
		if strings.HasPrefix(line, "+CGLA") || strings.HasPrefix(line, "+CSIM") || apduATCommandName(line) != "" {
			return true
		}
	}
	return false
}

func hasADBAuthResponse(response string) bool {
	if strings.Contains(strings.ToUpper(response), "QADBKEY") {
		return true
	}
	// An unframed legacy challenge can arrive late, after its request timed out.
	for _, line := range strings.FieldsFunc(response, func(r rune) bool { return r == '\n' || r == '|' }) {
		line = strings.TrimSpace(line)
		if len(line) == 8 && strings.Trim(line, "0123456789") == "" {
			return true
		}
	}
	return false
}
