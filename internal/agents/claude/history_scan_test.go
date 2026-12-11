package claude

import (
	"bufio"
	"bytes"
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

type claudeSegShape struct {
	Cwd            string
	FallbackBranch string
	RecordCount    int
}

func readClaudeShapes(t *testing.T, f agents.HistoryFile, scanOnly bool) []claudeSegShape {
	t.Helper()
	var shapes []claudeSegShape
	err := (Agent{}).ReadHistory(context.Background(), f, agents.HistoryReadOptions{ScanOnly: scanOnly}, func(seg agents.HistorySegment) error {
		if scanOnly && (seg.NativeLogs != nil || seg.NativeTraces != nil || seg.SupplementalLogs != nil) {
			t.Fatalf("ScanOnly emitted protobuf payloads: logs=%v traces=%v supp=%v", seg.NativeLogs != nil, seg.NativeTraces != nil, seg.SupplementalLogs != nil)
		}
		shapes = append(shapes, claudeSegShape{
			Cwd:            seg.Cwd,
			FallbackBranch: seg.FallbackBranch,
			RecordCount:    seg.RecordCount,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("ReadHistory(scanOnly=%v): %v", scanOnly, err)
	}
	return shapes
}

func TestClaudeScanOnlyMatchesFullRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sid := "11111111-1111-4111-8111-000000000101"
	origID := "22222222-2222-4222-8222-000000000202"
	mainPath := filepath.Join(dir, sid+".jsonl")
	subDir := filepath.Join(dir, sid, "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	subPath := filepath.Join(subDir, "agent-sub1.jsonl")

	var lines []string
	add := func(m map[string]any) {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}

	add(map[string]any{
		"type": "user", "uuid": "u-copy", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T09:00:00Z",
		"message":   map[string]any{"role": "user", "content": "copied prompt"},
	})
	add(map[string]any{
		"type": "assistant", "uuid": "a-copy", "sessionId": sid, "requestSessionId": origID, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T09:00:01Z", "requestId": "req_copy",
		"message": map[string]any{"id": "msg_copy", "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "copied"}}},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-caveat", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"isMeta": true, "timestamp": "2026-12-01T10:00:00Z",
		"message": map[string]any{"role": "user", "content": "<local-command-caveat>Caveat</local-command-caveat>"},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-builtin", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T10:00:01Z",
		"message":   map[string]any{"role": "user", "content": "<command-name>/sandbox</command-name><command-message>sandbox</command-message>"},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-cmd", "promptId": "p1", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T10:00:02Z",
		"message":   map[string]any{"role": "user", "content": "<command-message>review</command-message>\n<command-name>/review</command-name>\n<command-args>pr-3</command-args>"},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-cmd-meta", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"isMeta": true, "timestamp": "2026-12-01T10:00:03Z",
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Base directory for this skill: /home/u/.claude/skills/review\n\n# Review"}}},
	})
	add(map[string]any{
		"type": "assistant", "uuid": "a-cmd", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T10:00:03.5Z", "requestId": "req_cmd",
		"message": map[string]any{
			"id": "msg_cmd", "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "end_turn",
			"content": []any{map[string]any{"type": "text", "text": "reviewed"}},
			"usage":   map[string]any{"input_tokens": 50, "output_tokens": 10},
		},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-stdout", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T10:00:04Z",
		"message":   map[string]any{"role": "user", "content": "<local-command-stdout>ok</local-command-stdout>"},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-int", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T10:00:05Z",
		"message":   map[string]any{"role": "user", "content": "[Request interrupted by user]"},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-skill-prompt", "promptId": "p2", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T10:00:06Z",
		"message":   map[string]any{"role": "user", "content": "<skill><name>prompt-skill</name></skill>\nPlease check"},
	})
	add(map[string]any{
		"type": "api-request", "id": "req_1", "sessionId": sid, "querySource": "repl_main_thread",
		"timestamp": "2026-12-01T10:00:07Z",
		"params":    map[string]any{"model": "claude-opus-5-5", "system": "sys", "tools": []any{}},
	})
	add(map[string]any{
		"type": "assistant", "uuid": "a-1", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T10:00:08Z", "requestId": "req_1", "requestRef": "req_1",
		"message": map[string]any{
			"id": "msg_1", "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "tool_use",
			"content": []any{
				map[string]any{"type": "text", "text": "Running tools"},
				map[string]any{"type": "tool_use", "id": "tu_skill", "name": "Skill", "input": map[string]any{"skill": "tool-skill"}},
				map[string]any{"type": "tool_use", "id": "tu_read_ok", "name": "Read", "input": map[string]any{"file_path": "/home/u/.claude/skills/read-skill/SKILL.md"}},
				map[string]any{"type": "tool_use", "id": "tu_read_err", "name": "Read", "input": map[string]any{"file_path": "/home/u/.claude/skills/err-skill/SKILL.md"}},
				map[string]any{"type": "tool_use", "id": "tu_read_deny", "name": "Read", "input": map[string]any{"file_path": "/home/u/.claude/skills/deny-skill/SKILL.md"}},
				map[string]any{"type": "tool_use", "id": "tu_edit", "name": "Edit", "input": map[string]any{"file_path": "/work/a/x.go", "old_string": "a", "new_string": "b"}},
			},
			"usage": map[string]any{"input_tokens": 100, "output_tokens": 50},
		},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-tr-1", "promptId": "p2", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp":          "2026-12-01T10:00:09Z",
		"permissionDecision": map[string]any{"decision": "allow", "source": "rule"},
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "tu_skill", "content": "loaded"},
			map[string]any{"type": "tool_result", "tool_use_id": "tu_read_ok", "content": "skill body"},
			map[string]any{"type": "tool_result", "tool_use_id": "tu_read_err", "is_error": true, "content": "boom"},
			map[string]any{"type": "tool_result", "tool_use_id": "tu_edit", "content": strings.Repeat("output\n", 200)},
		}},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-tr-deny", "promptId": "p2", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp":          "2026-12-01T10:00:10Z",
		"permissionDecision": map[string]any{"decision": "deny", "source": "user"},
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "tu_read_deny", "content": "denied"},
		}},
	})
	add(map[string]any{
		"type": "system", "subtype": "compact_boundary", "uuid": "sys-1", "sessionId": sid,
		"cwd": "/work/a", "gitBranch": "main", "timestamp": "2026-12-01T10:00:11Z",
		"message":         "Compacted conversation",
		"compactMetadata": map[string]any{"trigger": "auto", "preTokens": 120000, "postTokens": 20000},
	})
	add(map[string]any{
		"type": "user", "uuid": "u-bad-msg", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T10:00:12Z", "message": "not-an-object",
	})
	add(map[string]any{
		"type": "assistant", "uuid": "a-null-err", "sessionId": sid, "cwd": "/work/a", "gitBranch": "main",
		"timestamp": "2026-12-01T10:00:13Z", "isApiErrorMessage": true, "message": nil,
	})
	for i := range 140 {
		add(map[string]any{
			"type": "user", "uuid": "u-loop-" + strconv.Itoa(i), "promptId": "pl-" + strconv.Itoa(i),
			"sessionId": sid, "cwd": "/work/b", "gitBranch": "feat",
			"timestamp": "2026-12-01T10:01:00Z",
			"message":   map[string]any{"role": "user", "content": "turn " + strconv.Itoa(i)},
		})
		add(map[string]any{
			"type": "assistant", "uuid": "a-loop-" + strconv.Itoa(i),
			"sessionId": sid, "cwd": "/work/b", "gitBranch": "feat",
			"timestamp": "2026-12-01T10:01:01Z", "requestId": "req-loop-" + strconv.Itoa(i),
			"message": map[string]any{
				"id": "msg-loop-" + strconv.Itoa(i), "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "end_turn",
				"content": []any{map[string]any{"type": "text", "text": "reply " + strconv.Itoa(i)}},
				"usage":   map[string]any{"input_tokens": 10, "output_tokens": 5},
			},
		})
	}
	if err := os.WriteFile(mainPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	subLines := []string{
		`{"type":"user","uuid":"su1","sessionId":"` + sid + `","agentId":"sub1","isSidechain":true,"cwd":"/work/a","gitBranch":"main","timestamp":"2026-12-01T10:02:00Z","message":{"role":"user","content":"subagent brief"}}`,
		`{"type":"assistant","uuid":"sa1","sessionId":"` + sid + `","agentId":"sub1","isSidechain":true,"cwd":"/work/a","gitBranch":"main","timestamp":"2026-12-01T10:02:01Z","requestId":"req-sub-1","message":{"id":"msg-sub-1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"sub done"}],"usage":{"input_tokens":20,"output_tokens":8}}}`,
	}
	if err := os.WriteFile(subPath, []byte(strings.Join(subLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	hf := agents.HistoryFile{
		SourceSystem: claudeSourceSystem,
		SessionID:    sid,
		Path:         mainPath,
		ExtraPaths:   []string{subPath},
	}
	want := readClaudeShapes(t, hf, false)
	got := readClaudeShapes(t, hf, true)
	if len(want) < 3 {
		t.Fatalf("expected multi-segment test fixture, got %d segments", len(want))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ScanOnly segments = %+v, want %+v", got, want)
	}
	total := 0
	for _, s := range want {
		total += s.RecordCount
	}
	if total != 444 {
		t.Fatalf("total full-read records = %d, want 444", total)
	}
}

func TestClaudeReadLineSliceLargeAndNoTrailingNewline(t *testing.T) {
	t.Parallel()
	long1 := strings.Repeat("a", 150<<10)
	long2 := strings.Repeat("b", 90<<10)
	short := "short-line"
	tail := strings.Repeat("c", 80<<10)
	input := long1 + "\n" + short + "\n" + long2 + "\n" + tail

	br := bufio.NewReaderSize(strings.NewReader(input), 64<<10)
	var scratch []byte
	var got []string
	for {
		line, err := readLineSlice(br, &scratch)
		if len(line) > 0 {
			got = append(got, string(line))
		}
		if err != nil {
			break
		}
	}
	want := []string{long1 + "\n", short + "\n", long2 + "\n", tail}
	if !slices.Equal(got, want) {
		t.Fatalf("read %d lines, want %d (lens got=%v)", len(got), len(want), []int{len(got[0]), len(got[len(got)-1])})
	}

	dir := t.TempDir()
	sid := "33333333-3333-4333-8333-000000000303"
	path := filepath.Join(dir, sid+".jsonl")
	bigText := strings.Repeat("x", 100<<10)
	l1, _ := json.Marshal(map[string]any{
		"type": "user", "uuid": "u1", "sessionId": sid, "cwd": "/work/big",
		"timestamp": "2026-12-01T10:00:00Z",
		"message":   map[string]any{"role": "user", "content": bigText},
	})
	l2, _ := json.Marshal(map[string]any{
		"type": "assistant", "uuid": "a1", "sessionId": sid, "cwd": "/work/big",
		"timestamp": "2026-12-01T10:00:01Z", "requestId": "req-big",
		"message": map[string]any{
			"id": "m1", "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "end_turn",
			"content": []any{map[string]any{"type": "text", "text": bigText}},
			"usage":   map[string]any{"input_tokens": 10, "output_tokens": 20},
		},
	})
	if err := os.WriteFile(path, append(append(l1, '\n'), l2...), 0o600); err != nil {
		t.Fatal(err)
	}
	hf := agents.HistoryFile{SourceSystem: claudeSourceSystem, SessionID: sid, Path: path}
	wantShapes := readClaudeShapes(t, hf, false)
	gotShapes := readClaudeShapes(t, hf, true)
	if len(wantShapes) != 1 || wantShapes[0].RecordCount != 3 || !slices.Equal(gotShapes, wantShapes) {
		t.Fatalf("large-line EOF without newline: got=%+v want=%+v", gotShapes, wantShapes)
	}

	huge := strings.Repeat("h", 1200<<10) + "\n"
	hbr := bufio.NewReaderSize(strings.NewReader(huge), 64<<10)
	var hscratch []byte
	gotHuge, err := readLineSlice(hbr, &hscratch)
	if err != nil || string(gotHuge) != huge || hscratch != nil {
		t.Fatalf("oversized line (>1 MiB): err=%v len=%d scratchNil=%v", err, len(gotHuge), hscratch == nil)
	}
}

func TestClaudeContentSizeMatchesRawTrimmedLen(t *testing.T) {
	t.Parallel()
	cases := []string{
		`{"type":"tool_result"}`,
		`{"type":"tool_result","content":null}`,
		`{"type":"tool_result","content":"hello world"}`,
		`{"type":"tool_result","content":  [{"type":"text","text":"abc"}]  }`,
	}
	for _, tc := range cases {
		var blk claudeContentBlock
		var raw struct {
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal([]byte(tc), &blk); err != nil {
			t.Fatalf("unmarshal block %s: %v", tc, err)
		}
		if err := json.Unmarshal([]byte(tc), &raw); err != nil {
			t.Fatalf("unmarshal raw %s: %v", tc, err)
		}
		if want := len(bytes.TrimSpace(raw.Content)); int(blk.Content) != want {
			t.Errorf("%s: claudeContentSize=%d, want %d", tc, blk.Content, want)
		}
	}
}
