package grok

import (
	"bytes"
	"cmp"
	"encoding/json"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func toolContent(t *grokTool) []*commonpb.KeyValue {
	var attrs []*commonpb.KeyValue
	if in := compactInput(t.input); in != "" {
		attrs = append(attrs, grokKV("tool_input", hookrun.TruncateBytes(in, grokContentMax)))
	}
	if t.name == "run_terminal_command" {
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(t.input, &in) == nil && in.Command != "" {
			attrs = append(attrs, grokKV("full_command", hookrun.TruncateBytes(in.Command, grokContentMax)))
		}
	}
	if msg := untypedError(t.output); msg != "" {
		return append(attrs, grokKV("error_message", hookrun.TruncateBytes(msg, grokErrorMax)))
	}
	if out := toolOutput(t.output); out != "" {
		attrs = append(attrs, grokKV("tool_output", hookrun.TruncateBytes(out, grokContentMax)))
	}
	return attrs
}

func compactInput(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil && m != nil {
		delete(m, "variant")
		b, err := json.Marshal(m)
		if err != nil {
			return ""
		}
		return string(b)
	}
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return ""
	}
	return buf.String()
}

func toolOutput(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var out struct {
		Type     string          `json:"type"`
		ExitCode json.RawMessage `json:"exit_code"`
		Output   json.RawMessage `json:"output"`
		TaskID   string          `json:"task_id"`
		Summary  string          `json:"summary"`
		Hint     string          `json:"retrieval_hint"`
		Text     string          `json:"text"`
		File     struct {
			Content string `json:"content"`
		} `json:"FileContent"`
		Edits struct {
			Output string `json:"tool_output_for_prompt"`
		} `json:"EditsApplied"`
		Listing struct {
			Content string `json:"content"`
		} `json:"Content"`
	}
	if json.Unmarshal(raw, &out) != nil {
		return compactInput(raw)
	}
	switch out.Type {
	case "Bash":
		return "exit: " + string(bytes.TrimSpace(out.ExitCode)) + "\n" + jsonText(out.Output)
	case "BackgroundTaskStarted":
		return "<task-id>" + out.TaskID + "</task-id>\n" + cmp.Or(out.Summary, out.Hint)
	case "Text":
		return out.Text
	case "ReadFile":
		return out.File.Content
	case "SearchReplace":
		return out.Edits.Output
	case "ListDir":
		return out.Listing.Content
	}
	return compactInput(raw)
}

func jsonText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var b []byte
	if json.Unmarshal(raw, &b) == nil {
		return string(b)
	}
	return compactInput(raw)
}

func (r *grokReplay) finishedRecord(e grokEnd) (grokRec, bool) {
	if r.ended[e.child] || !r.sameTeamChild(e.child) {
		return grokRec{}, false
	}
	var status string
	switch e.status {
	case "completed":
		status = "completed"
	case "cancelled", "canceled":
		status = "aborted"
	case "error", "failed":
		status = "error"
	default:
		return grokRec{}, false
	}
	r.ended[e.child] = true
	attrs := hookrun.AgentAttrs(map[string]any{}, e.child, "")
	attrs[semconv.TermaOperationStatusKey] = status
	if v, _, ok := hookrun.JSONNumber(e.durationMs, true); ok {
		attrs[semconv.TermaOperationDurationMsKey] = int64(v)
	}
	return grokRec{event: semconv.TermaSubagentEndEvent, line: e.line, at: e.at, attrs: r.suppAttrs(attrs)}, true
}

func (r *grokReplay) prepCount(t *grokTool) {
	if t.name == toolSpawnSubagent {
		if attrs, child, err := parseSubagentCall(t.output, r.id, t.id); err == nil {
			t.child, t.childCallAttrs, t.childVerdict = child, attrs, grokChildVerdict{sameTeam: true}
			r.children[child] = t.childVerdict
		}
	}
	if paths, ok := explicitPaths(t); ok && grokFileTools[t.name] {
		targets := map[string]bool{}
		for _, path := range paths {
			if abs, _, ok := r.paths.resolve(r.summary.Info.Cwd, path); ok {
				targets[targetKey(abs)] = true
			}
		}
		for abs := range targets {
			if len(targets) == 1 {
				t.filePath = abs
			}
		}
	}
}
