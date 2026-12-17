package coach

import (
	"encoding/json"
	"strings"
)

func CallFrom(tool string, input, response json.RawMessage, edit bool) Call {
	return Call{Tool: tool, Shape: InputShape(input), Input: string(input), Failed: Failed(response), Edit: edit}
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
