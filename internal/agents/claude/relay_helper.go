package claude

import (
	"regexp"
	"strings"
)

const relayAuthHeaderArgs = " relay auth-header --json"

func relayAuthHeaderCommand(terma string) string {
	q := "'" + strings.ReplaceAll(terma, "'", `'\''`) + "'"
	if strings.ContainsAny(terma, `/\`) {
		return "[ -x " + q + " ] && " + q + relayAuthHeaderArgs + " || echo '{}'"
	}
	return "command -v " + q + " >/dev/null 2>&1 && " + q + relayAuthHeaderArgs + " || echo '{}'"
}

var relayHelperParts = regexp.MustCompile(`^(?:\[ -x ('(?:[^']|'\\'')+') \]|command -v ('(?:[^']|'\\'')+') >/dev/null 2>&1) && ('(?:[^']|'\\'')+') relay auth-header --json \|\| echo '\{\}'$`)

func relayHelperBinary(value string) (string, bool) {
	m := relayHelperParts.FindStringSubmatch(value)
	if m == nil {
		return "", false
	}
	guard := m[1]
	if guard == "" {
		guard = m[2]
	}
	if guard != m[3] {
		return "", false
	}
	bin := strings.ReplaceAll(guard[1:len(guard)-1], `'\''`, "'")
	if relayAuthHeaderCommand(bin) != value {
		return "", false
	}
	return bin, true
}

func isOwnRelayHelperSyntax(value string) bool {
	_, ok := relayHelperBinary(value)
	return ok
}

func isOwnRelayHelperFor(goos, value string) bool {
	return goos != "windows" && isOwnRelayHelperSyntax(value)
}
