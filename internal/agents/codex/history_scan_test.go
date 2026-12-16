package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type codexSegShape struct {
	Cwd             string
	FallbackRepoURL string
	FallbackBranch  string
	RecordCount     int
}

func readCodexShapes(t *testing.T, f agents.HistoryFile, includeSupp, scanOnly bool) []codexSegShape {
	t.Helper()
	var shapes []codexSegShape
	err := (Agent{}).ReadHistory(context.Background(), f, agents.HistoryReadOptions{
		IncludeSupplemental: includeSupp,
		ScanOnly:            scanOnly,
	}, func(seg agents.HistorySegment) error {
		if scanOnly && (seg.NativeLogs != nil || seg.NativeTraces != nil || seg.SupplementalLogs != nil) {
			t.Fatalf("ScanOnly emitted protobuf payloads: logs=%v traces=%v supp=%v", seg.NativeLogs != nil, seg.NativeTraces != nil, seg.SupplementalLogs != nil)
		}
		shapes = append(shapes, codexSegShape{
			Cwd:             seg.Cwd,
			FallbackRepoURL: seg.FallbackRepoURL,
			FallbackBranch:  seg.FallbackBranch,
			RecordCount:     seg.RecordCount,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("ReadHistory(includeSupp=%v, scanOnly=%v): %v", includeSupp, scanOnly, err)
	}
	return shapes
}

func TestCodexScanOnlyMatchesFullRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sid := "019c0de0-0000-7000-8000-000000000901"
	path := filepath.Join(dir, "rollout-2026-12-01T10-00-00-"+sid+".jsonl")

	var lines []string
	add := func(ts, typ string, payload map[string]any) {
		b, err := json.Marshal(map[string]any{"timestamp": ts, "type": typ, "payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}

	add("2026-12-01T10:00:00Z", "session_meta", map[string]any{
		"id": sid, "timestamp": "2026-12-01T10:00:00Z", "cwd": "/work/a",
		"originator": "codex_cli_rs", "cli_version": "0.159.3", "model_provider": "openai",
		"git": map[string]any{"branch": "main", "repository_url": "https://github.com/acme/repo-a.git"},
	})
	add("2026-12-01T10:00:01Z", "event_msg", map[string]any{"type": "task_started", "turn_id": "turn-1"})
	add("2026-12-01T10:00:01Z", "turn_context", map[string]any{"turn_id": "turn-1", "cwd": "/work/a", "model": "gpt-6.2-astra"})
	add("2026-12-01T10:00:02Z", "response_item", map[string]any{
		"type": "message", "role": "developer",
		"content": []any{map[string]any{"type": "input_text", "text": "<skill><name>dev-skill</name></skill>"}},
	})
	add("2026-12-01T10:00:03Z", "response_item", map[string]any{
		"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": "<environment_context><skill><name>env-skill</name></skill></environment_context>"}},
	})
	add("2026-12-01T10:00:04Z", "event_msg", map[string]any{"type": "user_message", "message": "hello <skill><name>prompt-skill</name></skill>"})
	add("2026-12-01T10:00:04Z", "response_item", map[string]any{
		"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": "hello <skill><name>prompt-skill</name></skill>"}},
	})
	add("2026-12-01T10:00:05Z", "response_item", map[string]any{
		"type": "function_call", "call_id": "c_skill_ok", "name": "read_file",
		"arguments": `{"path":"/home/u/.codex/skills/tool-skill/SKILL.md"}`,
	})
	add("2026-12-01T10:00:06Z", "response_item", map[string]any{
		"type": "function_call_output", "call_id": "c_skill_ok", "output": "ok body",
	})
	add("2026-12-01T10:00:07Z", "response_item", map[string]any{
		"type": "function_call", "call_id": "c_skill_fail", "name": "read_file",
		"arguments": `{"path":"/home/u/.codex/skills/fail-skill/SKILL.md"}`,
	})
	add("2026-12-01T10:00:08Z", "response_item", map[string]any{
		"type": "function_call_output", "call_id": "c_skill_fail", "output": `{"exit_code":1}`,
	})
	add("2026-12-01T10:00:09Z", "response_item", map[string]any{
		"type": "custom_tool_call", "call_id": "c_custom", "name": "apply_patch", "input": "*** Begin Patch",
	})
	add("2026-12-01T10:00:10Z", "response_item", map[string]any{
		"type": "custom_tool_call_output", "call_id": "c_custom", "output": "patched",
	})
	add("2026-12-01T10:00:11Z", "event_msg", map[string]any{
		"type": "item_completed",
		"item": map[string]any{
			"type": "CommandExecution", "id": "cmd_1", "status": "completed",
			"command": []string{"go", "test"}, "formatted_output": "ok",
		},
	})
	add("2026-12-01T10:00:12Z", "compacted", map[string]any{"message": "summary", "trigger": "auto", "pre_tokens": 50000, "post_tokens": 10000})
	add("2026-12-01T10:00:13Z", "event_msg", map[string]any{"type": "context_compacted", "trigger": "auto"})
	add("2026-12-01T10:00:14Z", "token_usage_record", map[string]any{
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 40, "total_tokens": 140},
	})
	add("2026-12-01T10:00:15Z", "response_item", map[string]any{
		"type": "message", "role": "assistant", "id": "msg_1",
		"content": []any{map[string]any{"type": "output_text", "text": "done"}},
	})
	add("2026-12-01T10:00:16Z", "event_msg", map[string]any{"type": "task_complete", "turn_id": "turn-1"})

	add("2026-12-01T10:01:00Z", "turn_context", map[string]any{"turn_id": "turn-2", "cwd": "/work/b", "model": "gpt-6.2-astra"})
	for i := range 140 {
		add("2026-12-01T10:01:01Z", "event_msg", map[string]any{"type": "user_message", "message": "turn " + strconv.Itoa(i)})
		add("2026-12-01T10:01:02Z", "token_usage_record", map[string]any{
			"usage": map[string]any{"input_tokens": 10 + i, "output_tokens": 5, "total_tokens": 15 + i},
		})
		add("2026-12-01T10:01:03Z", "response_item", map[string]any{
			"type": "message", "role": "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": "reply " + strconv.Itoa(i)}},
		})
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	hf := agents.HistoryFile{SourceSystem: codexSourceSystem, SessionID: sid, Path: path}
	for _, includeSupp := range []bool{false, true} {
		want := readCodexShapes(t, hf, includeSupp, false)
		got := readCodexShapes(t, hf, includeSupp, true)
		if len(want) < 3 {
			t.Fatalf("includeSupp=%v: expected multi-segment fixture, got %d", includeSupp, len(want))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("includeSupp=%v: ScanOnly segments = %+v, want %+v", includeSupp, got, want)
		}
	}
}

func TestCodexReadLineLargeAndNoTrailingNewline(t *testing.T) {
	t.Parallel()
	long1 := strings.Repeat("a", 150<<10)
	short := "short"
	tail := strings.Repeat("z", 90<<10)
	br := bufio.NewReaderSize(strings.NewReader(long1+"\n"+short+"\n"+tail), 64<<10)
	var scratch []byte
	var got []string
	for {
		line, err := readCodexLine(br, &scratch)
		if len(line) > 0 {
			got = append(got, string(line))
		}
		if err != nil {
			break
		}
	}
	want := []string{long1 + "\n", short + "\n", tail}
	if !slices.Equal(got, want) {
		t.Fatalf("got %d lines, want %d", len(got), len(want))
	}

	dir := t.TempDir()
	sid := "019c0de0-0000-7000-8000-000000000902"
	path := filepath.Join(dir, "rollout-2026-12-01T10-00-00-"+sid+".jsonl")
	big := strings.Repeat("w", 100<<10)
	l1, _ := json.Marshal(map[string]any{
		"timestamp": "2026-12-01T10:00:00Z", "type": "session_meta",
		"payload": map[string]any{"id": sid, "cwd": "/work/big"},
	})
	l2, _ := json.Marshal(map[string]any{
		"timestamp": "2026-12-01T10:00:01Z", "type": "event_msg",
		"payload": map[string]any{"type": "user_message", "message": big},
	})
	l3, _ := json.Marshal(map[string]any{
		"timestamp": "2026-12-01T10:00:02Z", "type": "response_item",
		"payload": map[string]any{
			"type": "message", "role": "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": big}},
		},
	})
	raw := append(append(append(append(l1, '\n'), l2...), '\n'), l3...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	hf := agents.HistoryFile{SourceSystem: codexSourceSystem, SessionID: sid, Path: path}
	wantFull := readCodexShapes(t, hf, true, false)
	gotScan := readCodexShapes(t, hf, true, true)
	if len(wantFull) != 1 || wantFull[0].RecordCount != 3 || !slices.Equal(gotScan, wantFull) {
		t.Fatalf("large-line EOF without newline: got=%+v want=%+v", gotScan, wantFull)
	}
}

func TestCodexOutputSuccessPrefixGuard(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     string
		decoded string
		want    bool
	}{
		{"plain ok text", `"all tests passed"`, "all tests passed", true},
		{"plain exit code error", `"Exit code: 2"`, "Exit code: 2", false},
		{"whitespace json error", `"  {\"exit_code\":1}"`, "  {\"exit_code\":1}", false},
		{"whitespace json ok", `"  {\"exit_code\":0}"`, "  {\"exit_code\":0}", true},
		{"array json error", `[{"text":" {\"is_error\":true}"}]`, ` {"is_error":true}`, false},
		{"first decision", `[{"text":"{\"success\":true}"},{"text":"{\"exit_code\":1}"}]`, `{"success":true}{"exit_code":1}`, true},
		{"joined decision", `[{"text":"{\"exit_"},{"text":"code\":1}"}]`, `{"exit_code":1}`, false},
		{"joined prefix", `[{"text":"Exit "},{"text":"code: 2"}]`, "Exit code: 2", false},
		{"metadata only", `[{"type":"image","text":"{\"is_error\":true}"}]`, `{"is_error":true}`, false},
		{"empty output", `""`, "", true},
	}
	for _, tc := range cases {
		if got := decodeCodexOutput([]byte(tc.raw)); got.success != tc.want || got.text != tc.decoded {
			t.Errorf("%s: got success %t, want %t", tc.name, got.success, tc.want)
		}
	}
}
