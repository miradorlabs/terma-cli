package coach

import (
	"encoding/json"
	"regexp"
	"strings"
)

func CallFrom(tool string, input, response json.RawMessage, edit bool) Call {
	c := Call{Tool: tool, Shape: InputShape(input), Input: CanonicalInput(input), Failed: Failed(response), Edit: edit, Command: commandOf(input)}
	if c.Failed {
		c.Error = ErrorText(response)
	}
	return c
}

func ErrorText(response json.RawMessage) string {
	var r map[string]json.RawMessage
	if json.Unmarshal(response, &r) != nil {
		return ""
	}
	for _, k := range []string{"error", "stderr", "output", "message"} {
		var s string
		if raw, ok := r[k]; ok && json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func commandOf(input json.RawMessage) string {
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, k := range commandKeys {
		var s string
		if raw, ok := in[k]; ok && json.Unmarshal(raw, &s) == nil {
			return s
		}
	}
	return ""
}

func CanonicalInput(input json.RawMessage) string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return string(input)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return string(input)
	}
	return string(out)
}

var (
	commandKeys = []string{"command", "cmd"}
	pathKeys    = []string{"file_path", "filePath", "path", "notebook_path", "absolute_path"}
)

func InputShape(input json.RawMessage) string {
	return InputShapeWith(input, commandKeys, pathKeys)
}

func InputShapeWith(input json.RawMessage, commands, paths []string) string {
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, k := range commands {
		if raw, ok := in[k]; ok {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				return CommandShape(s)
			}
			var argv []string
			if json.Unmarshal(raw, &argv) == nil {
				if len(argv) >= 3 && strings.HasPrefix(argv[1], "-") && strings.HasSuffix(argv[1], "c") {
					return CommandShape(argv[2])
				}
				return CommandShape(strings.Join(argv, " "))
			}
		}
	}
	for _, k := range paths {
		var s string
		if raw, ok := in[k]; ok && json.Unmarshal(raw, &s) == nil && s != "" {
			return s
		}
	}
	return ""
}

func Failed(response json.RawMessage) bool {
	var r map[string]json.RawMessage
	if json.Unmarshal(response, &r) != nil {
		return false
	}
	for _, k := range []string{"exit_code", "exitCode"} {
		var code float64
		if raw, ok := r[k]; ok && json.Unmarshal(raw, &code) == nil && code != 0 {
			return true
		}
	}
	for _, k := range []string{"success"} {
		var b bool
		if raw, ok := r[k]; ok && json.Unmarshal(raw, &b) == nil && !b {
			return true
		}
	}
	for _, k := range []string{"is_error", "isError"} {
		var b bool
		if raw, ok := r[k]; ok && json.Unmarshal(raw, &b) == nil && b {
			return true
		}
	}
	for _, k := range []string{"status"} {
		var s string
		if raw, ok := r[k]; ok && json.Unmarshal(raw, &s) == nil {
			switch strings.ToLower(s) {
			case "error", "failed", "failure", "denied", "rejected":
				return true
			}
		}
	}
	if raw, ok := r["error"]; ok {
		t := strings.TrimSpace(string(raw))
		return t != "" && t != "null" && t != `""` && t != "false" && t != "{}"
	}
	return false
}

var (
	errTimestamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[t ]\d{2}:\d{2}(:\d{2})?(\.\d+)?(z|[+-]\d{2}:?\d{2})?|\b\d{1,2}:\d{2}(:\d{2})?\b`)
	errPath      = regexp.MustCompile(`(?:[a-z]:\\|~?/|\./|\.\./)[^\s:'"()\[\]]+`)
	errHex       = regexp.MustCompile(`\b(?:0x)?[0-9a-f]{7,}\b`)
	errNumber    = regexp.MustCompile(`\d+(\.\d+)?`)
)

const maxErrorKey = 512

func NormalizeError(text string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	t := strings.ToLower(first)
	t = errTimestamp.ReplaceAllString(t, "<t>")
	t = errPath.ReplaceAllString(t, "<p>")
	t = errHex.ReplaceAllString(t, "<h>")
	t = errNumber.ReplaceAllString(t, "<n>")
	t = spaces.ReplaceAllString(strings.TrimSpace(t), " ")
	if len(t) > maxErrorKey {
		t = t[:maxErrorKey]
	}
	return t
}
