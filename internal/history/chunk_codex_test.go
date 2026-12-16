package history

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestNativeResultCommandEvidence(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if src.Name() != "codex" {
			continue
		}
		for _, tc := range []struct {
			name                                                   string
			conflict, malformed, outside, denied, failed, positive bool
		}{
			{name: "malformed-denial", malformed: true, denied: true},
			{name: "malformed-directory", malformed: true, outside: true},
			{name: "interactive-conflict", conflict: true},
			{name: "refused", denied: true},
			{name: "failed-wrapper", failed: true},
			{name: "successful-looking-wrapper", failed: true, positive: true},
			{name: "success", positive: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				id, cwd := confID("result", 2), t.TempDir()
				r := new(codexConfRollout)
				r.meta(id, cwd, nil).add("response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "w", "input": "qa"})
				tool := "exec_command"
				if tc.conflict {
					tool = "request_user_input"
				}
				if tc.conflict || tc.malformed {
					r.call("child", tool, "qa")
				}
				item := map[string]any{"type": "CommandExecution", "id": "child", "cwd": cwd, "command": []string{"qa"}, "status": "completed", "exit_code": 0, "formatted_output": "inner-only"}
				if tc.failed {
					item["status"], item["exit_code"] = "failed", 1
				}
				if tc.denied {
					item["status"] = "declined"
				}
				if tc.outside {
					item["cwd"] = t.TempDir()
				}
				if tc.malformed {
					item["duration"] = 42
				}
				r.add("event_msg", map[string]any{"type": "item_completed", "item": item})
				if tc.malformed {
					r.result("child", "inner-only")
				}
				outer := "outer-only"
				if tc.failed && !tc.positive {
					outer = `{"exit_code":1,"output":"outer-only"}`
				}
				r.add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "w", "output": []map[string]string{{"type": "input_text", "text": outer}}})
				r.call("next", "write_stdin", "qa").result("next", "tail-only").call("safe", "other", "qa").result("safe", "sibling-only")
				path := filepath.Join(cwd, "history.jsonl")
				if err := os.WriteFile(path, []byte(strings.Join(r.lines, "\n")), 0600); err != nil {
					t.Fatal(err)
				}
				var segments []agents.HistorySegment
				err := src.ReadHistory(t.Context(), agents.HistoryFile{SessionID: id, Path: path}, agents.HistoryReadOptions{AdmitPath: func(_, target string, _ bool) bool { return target == cwd }}, func(s agents.HistorySegment) error { segments = append(segments, s); return nil })
				if err != nil || len(segments) != 1 {
					t.Fatal("missing result segment")
				}
				for _, tools := range []bool{false, true} {
					for _, prompts := range []bool{false, true} {
						records, wire, dropped := resultWire(t, segments[0], confFilter(), config.Policy{IncludeToolContent: tools, IncludePrompts: prompts})
						if len(records) != 4 || dropped != 0 {
							t.Fatal("result metadata lost")
						}
						allowed := tools && !tc.denied && !tc.conflict && !tc.malformed
						details := allowed && (!tc.failed || prompts)
						for marker, want := range map[string]bool{"inner-only": details, "outer-only": details, "tail-only": allowed, "sibling-only": tools} {
							if bytes.Count(wire, []byte(marker)) != map[bool]int{true: 1}[want] {
								t.Errorf("wrong result eligibility tools=%t prompts=%t", tools, prompts)
							}
						}
						if uniqueValue(records[1].Attributes, "success").GetBoolValue() != (!tc.failed || tc.positive) {
							t.Error("wrapper status changed")
						}
						if details && uniqueValue(records[1].Attributes, "output").GetStringValue() != outer {
							t.Error("lost wrapper detail")
						}
					}
				}
			})
		}
		return
	}
	t.Fatal("missing source")
}

func TestNativeResultDeclinedEchoAndKindReplay(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if src.Name() != "codex" {
			continue
		}
		cwd, id := t.TempDir(), confID("replay", 1)
		r := new(codexConfRollout)
		r.meta(id, cwd, nil).turn(confID("turn", 1), cwd)
		r.call("declinedecho", "exec_command", "printf qa")
		r.add("event_msg", map[string]any{"type": "item_completed", "item": map[string]any{
			"type": "CommandExecution", "id": "declinedecho", "status": "declined", "duration": "unknown", "exit_code": 0, "cwd": cwd, "command": []string{"qa"}, "formatted_output": "",
		}}).result("declinedecho", "denied-echo-text")
		r.call("kind", "request_user_input", "printf qa")
		r.add("event_msg", map[string]any{"type": "item_completed", "item": map[string]any{
			"type": "CommandExecution", "id": "kind", "status": "completed", "exit_code": 0, "cwd": cwd, "command": []string{"qa"}, "formatted_output": "conflicting-kind-text",
		}}).result("kind", "conflicting-kind-text")
		r.call("sibling", "exec_command", "printf qa").result("sibling", "permitted-sibling-text").usage(20)
		path := filepath.Join(cwd, "history.jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(r.lines, "\n")), 0600); err != nil {
			t.Fatal(err)
		}
		var segments []agents.HistorySegment
		err := src.ReadHistory(t.Context(), agents.HistoryFile{Path: path, SessionID: id}, agents.HistoryReadOptions{}, func(seg agents.HistorySegment) error { segments = append(segments, seg); return nil })
		if err != nil || len(segments) != 1 {
			t.Fatal("unexpected replay segments")
		}
		for _, tools := range []bool{false, true} {
			for _, prompts := range []bool{false, true} {
				records, wire, dropped := resultWire(t, segments[0], confFilter(), config.Policy{IncludeToolContent: tools, IncludePrompts: prompts})
				if dropped != 0 || len(records) != 3 {
					t.Fatal("unexpected result count")
				}
				for i, callID := range []string{"declinedecho", "kind", "sibling"} {
					if uniqueValue(records[i].Attributes, "call_id").GetStringValue() != callID || !uniqueValue(records[i].Attributes, "success").GetBoolValue() {
						t.Fatal("unexpected result identity or supplied status")
					}
				}
				echo := bytes.Count(wire, []byte("denied-echo-text"))
				kind := bytes.Count(wire, []byte("conflicting-kind-text"))
				sibling := bytes.Count(wire, []byte("permitted-sibling-text"))
				t.Logf("tools=%t prompts=%t declined=%d conflict=%d sibling=%d", tools, prompts, echo, kind, sibling)
				if echo != 0 || kind != 0 || sibling != map[bool]int{true: 1}[tools] {
					t.Fatal("unexpected wire copy count")
				}
			}
		}
		return
	}
	t.Fatal("missing source")
}
