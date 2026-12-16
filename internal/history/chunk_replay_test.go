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

func TestNativeResultSkippedClaudeDenial(t *testing.T) {
	const ts = "2026-12-01T00:00:00Z"
	for _, kind := range []string{"first", "last", "timestamp", "envelope", "meta", "assistant", "copied"} {
		t.Run(kind, func(t *testing.T) {
			sid, cwd := confID("result", 1), t.TempDir()
			uses := append(claudeConfToolUse("child", "qa"), claudeConfToolUse("sibling", "qa")...)
			results := claudeConfResult("child", "restricted-copy")
			bad := map[string]any{"type": "text", "text": 42}
			skipped := claudeConfUser(sid, cwd, ts, results, claudeConfLine{"permissionDecision": map[string]string{"decision": "deny"}})
			switch kind {
			case "first":
				skipped["message"] = map[string]any{"content": append([]any{bad}, results...)}
			case "last":
				skipped["message"] = map[string]any{"content": append(results, bad)}
			case "timestamp":
				skipped["timestamp"] = 42
			case "envelope":
				skipped["message"] = map[string]any{"id": 42, "content": results}
			case "meta":
				skipped["isMeta"] = true
			case "assistant":
				skipped["type"] = "assistant"
				skipped["message"] = map[string]any{"content": claudeConfToolUse("child", "qa")}
			case "copied":
				skipped["sessionId"] = confID("other", 2)
			}
			lines := confLines(claudeConfAssistant(sid, cwd, ts, "req", "tool_use", 1, uses), skipped,
				claudeConfUser(sid, cwd, ts, append(results, claudeConfResult("sibling", "independent-copy")...)))
			checkReplayWire(t, "claude", sid, cwd, lines, []string{"child", "sibling"}, kind == "copied", false)
		})
	}
}

func TestNativeResultWrapperReplay(t *testing.T) {
	for _, kind := range []string{"timestamp-first", "timestamp-last", "timestamp-before-call", "missing", "blank", "ordinary", "unrelated"} {
		t.Run(kind, func(t *testing.T) {
			sid, cwd := confID("result", 1), t.TempDir()
			r := new(codexConfRollout)
			r.meta(sid, cwd, nil).add("response_item", map[string]any{"type": "custom_tool_call", "call_id": "wrapper", "name": "exec", "input": "qa"})
			call := map[string]any{"type": "function_call", "call_id": "child", "arguments": "{}"}
			switch kind {
			case "blank":
				call["name"] = " \t "
			case "missing":
			default:
				call["name"] = "exec_command"
			}
			const declined = `"type":"response_item","payload":{"type":"function_call_output","call_id":"child","status":"declined","output":"restricted-copy"}`
			if kind == "timestamp-before-call" {
				r.lines = append(r.lines, `{`+declined+`,"timestamp":42}`)
			}
			r.add("response_item", call)
			switch kind {
			case "timestamp-first":
				r.lines = append(r.lines, `{"timestamp":42,`+declined+`}`)
			case "timestamp-last":
				r.lines = append(r.lines, `{`+declined+`,"timestamp":42}`)
			case "unrelated":
				r.lines = append(r.lines, `{"type":"response_item","payload":{"type":"message","role":"assistant"},"timestamp":42}`)
			}
			r.result("child", "restricted-copy").add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "wrapper", "output": "restricted-copy"})
			ids := []string{"child", "wrapper"}
			if strings.HasPrefix(kind, "timestamp") {
				r.call("tail", "write_stdin", "qa").result("tail", "restricted-copy")
				ids = append(ids, "tail")
			}
			r.call("sibling", "other", "qa").result("sibling", "independent-copy")
			promptOnly := kind == "blank" || kind == "missing"
			checkReplayWire(t, "codex", sid, cwd, strings.Join(r.lines, "\n"), append(ids, "sibling"), kind == "ordinary" || kind == "unrelated", promptOnly)
		})
	}
}

func checkReplayWire(t *testing.T, agent, sid, cwd, lines string, ids []string, ordinary, promptOnly bool) {
	t.Helper()
	path := filepath.Join(cwd, "history.jsonl")
	if err := os.WriteFile(path, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}
	_, sources := historySources(t)
	for _, src := range sources {
		if src.Name() != agent {
			continue
		}
		read := func(scan bool) agents.HistorySegment {
			t.Helper()
			var segments []agents.HistorySegment
			err := src.ReadHistory(t.Context(), agents.HistoryFile{SessionID: sid, Path: path}, agents.HistoryReadOptions{ScanOnly: scan}, func(s agents.HistorySegment) error {
				segments = append(segments, s)
				return nil
			})
			if err != nil || len(segments) != 1 {
				t.Fatalf("scan=%t segments=%d error=%t", scan, len(segments), err != nil)
			}
			return segments[0]
		}
		segment := read(false)
		if read(true).RecordCount != segment.RecordCount {
			t.Fatal("scan and full record counts differ")
		}
		key := "call_id"
		if agent == "claude" {
			key = "tool_use_id"
		}
		for _, tools := range []bool{false, true} {
			for _, prompts := range []bool{false, true} {
				records, wire, dropped := resultWire(t, segment, confFilter(), config.Policy{IncludeToolContent: tools, IncludePrompts: prompts})
				if dropped != 0 || len(records) != len(ids) {
					t.Fatal("lost result metadata")
				}
				for i, record := range records {
					if uniqueValue(record.Attributes, key).GetStringValue() != ids[i] || !uniqueValue(record.Attributes, "success").GetBoolValue() {
						t.Fatal("result identity or status changed")
					}
				}
				want := 0
				if tools && (ordinary || promptOnly && prompts) {
					want = len(ids) - 1
				}
				copies := bytes.Count(wire, []byte("restricted-copy"))
				siblings := bytes.Count(wire, []byte("independent-copy"))
				t.Logf("tools=%t prompts=%t copies=%d sibling=%d", tools, prompts, copies, siblings)
				if copies != want || siblings != map[bool]int{true: 1}[tools] {
					t.Error("wrong wire copies")
				}
			}
		}
		return
	}
	t.Fatal("missing source")
}
