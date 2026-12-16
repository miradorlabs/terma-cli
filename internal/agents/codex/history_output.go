package codex

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/historyresult"
)

type decodedOutput struct {
	text               string
	supported, success bool
}

func decodeCodexOutput(raw []byte) decodedOutput {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return decodedOutput{supported: true, success: true}
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return decodedOutput{text: s, supported: true, success: outputSuccess(s)}
		}
	}
	if raw[0] == '[' {
		var joined historyresult.TextJoiner
		var decided, success, invalidText bool
		supported := true
		valid := historyresult.VisitParts(raw, func(part historyresult.TextPart) {
			if part.TextKind == 0 {
				return
			}
			if part.TextKind != '"' {
				supported = false
				invalidText = invalidText || part.TextKind != 'n'
				return
			}
			if part.Typed {
				switch part.Type {
				case "text", "input_text", "output_text":
				default:
					supported = false
				}
			} else if part.Other {
				supported = false
			}
			joined.Add(part.Text, "")
			if !decided {
				decided, success = checkOutputJSON(strings.TrimSpace(part.Text))
			}
		})
		if valid && !invalidText {
			text := joined.String()
			if !decided {
				success = outputSuccess(text)
			}
			return decodedOutput{text: text, supported: supported, success: success}
		}
	}
	text := string(raw)
	return decodedOutput{text: text, success: outputSuccess(text)}
}

func checkOutputJSON(s string) (decided, ok bool) {
	if len(s) == 0 || s[0] != '{' {
		return false, true
	}
	var obj struct {
		ExitCode *int64 `json:"exit_code"`
		IsError  bool   `json:"is_error"`
		Success  *bool  `json:"success"`
	}
	if json.Unmarshal([]byte(s), &obj) != nil {
		return false, true
	}
	if obj.ExitCode != nil {
		return true, *obj.ExitCode == 0
	}
	if obj.Success != nil {
		return true, *obj.Success
	}
	if obj.IsError {
		return true, false
	}
	return false, true
}

func outputSuccess(decoded string) bool {
	if decided, ok := checkOutputJSON(strings.TrimSpace(decoded)); decided {
		return ok
	}
	for _, prefix := range []string{"Process exited with code ", "Exit code: "} {
		if _, rest, ok := strings.Cut(decoded, prefix); ok {
			rest = strings.TrimSpace(rest)
			if len(rest) > 0 && rest[0] != '0' {
				return false
			}
		}
	}
	return true
}
