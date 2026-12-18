package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestHistoryCodexForeignItemCwd(t *testing.T) {
	repo, foreign := workPath("repo-a"), workPath("repo-b")
	lines := []string{
		`{"type":"session_meta","payload":{"cwd":` + jsonText(repo) + `}}`,
		shortCommand("local", "LOCAL"),
		`{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"patch","name":"apply_patch","input":"patch"}}`,
		fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"patch","status":"completed","cwd":%s,"stdout":"FOREIGN_PATCH"}}}`, jsonText(foreign)),
		`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"patch","output":"FOREIGN_FOLLOWUP"}}`,
		strings.Replace(shortCommand("foreign", "FOREIGN_COMMAND"), `"id":"foreign"`, `"id":"foreign","cwd":`+jsonText(foreign), 1),
	}
	for i, path := range []string{repo + " ", repo + "/link/.."} {
		id := fmt.Sprintf("ambiguous-%d", i)
		lines = append(lines, strings.Replace(shortCommand(id, "FOREIGN_ALIAS"), `"id":`+jsonText(id), `"id":`+jsonText(id)+`,"cwd":`+jsonText(path), 1))
	}
	file := agents.HistoryFile{SessionID: "sess-orphan", Path: writeCodexRollout(t, t.TempDir(), "rollout-cwd.jsonl", strings.Join(lines, "\n"), 0600)}
	for _, scan := range []bool{true, false} {
		got := readCodexShapes(t, file, false, scan)
		if len(got) != 1 || got[0].RecordCount != 2 {
			t.Errorf("scan=%t expected only start and local command, got %+v", scan, got)
		}
	}
	_, wire := readCodexLines(t, lines)
	if strings.Contains(wire, "FOREIGN") || !strings.Contains(wire, "LOCAL") {
		t.Error("foreign result admitted or local result lost")
	}
}

func TestHistoryCodexSubdirectoryCommand(t *testing.T) {
	repo := initCodexOriginRepo(t, "orchard", "https://example.com/orchard.git")
	sub := filepath.Join(repo, "seeds")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	command := fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"now","item":{"type":"CommandExecution","id":"inner","cwd":%s,"source":"unified_exec_startup","command":["cat","seed.txt"],"exit_code":0,"aggregated_output":"TOY_SUBDIR_RESULT"}}}`, jsonText(fileURL(sub)))
	for _, multi := range []bool{false, true} {
		lines := []string{
			`{"type":"turn_context","payload":{"turn_id":"now","cwd":` + jsonText(repo) + `}}`,
			command,
		}
		if multi {
			lines = append([]string{`{"type":"turn_context","payload":{"turn_id":"old","cwd":` + jsonText(t.TempDir()) + `}}`}, lines...)
		}
		file := agents.HistoryFile{SessionID: "sess-orphan", Path: writeCodexRollout(t, t.TempDir(), "rollout-subdir.jsonl", strings.Join(lines, "\n"), 0600)}
		for _, scan := range []bool{true, false} {
			got := readCodexShapes(t, file, false, scan)
			if len(got) != 1 || got[0].Cwd != repo || got[0].RecordCount != 2 {
				t.Errorf("multi=%t scan=%t expected start and command, got %+v", multi, scan, got)
			}
		}
		if _, wire := readCodexLines(t, lines); !strings.Contains(wire, "TOY_SUBDIR_RESULT") {
			t.Errorf("multi=%t lost subdirectory output", multi)
		}
	}
}

func TestHistoryCodexAmbiguousItemPaths(t *testing.T) {
	p := newCodexHistoryParser("sess", false, true, nil)
	p.cwd = t.TempDir()
	for _, path := range []string{fileURL(p.cwd) + "/%2e%2e/seeds", fileURL(p.cwd) + "?ambiguous", fileURL(p.cwd) + "#ambiguous"} {
		if _, ok := p.resultCwd(path); ok {
			t.Errorf("admitted %q", path)
		}
	}
}

func TestHistoryCodexDirectPatchTimingAndError(t *testing.T) {
	a := codexLiveResults(t,
		`{"timestamp":"2026-12-17T10:00:00Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"direct","name":"apply_patch","input":"patch"}}`,
		`{"timestamp":"2026-12-17T10:00:00.041Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"direct","status":"failed","stdout":"progress","stderr":"apply_patch verification failed: missing"}}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"direct","output":"duplicate"}}`)["direct"]
	if got := cxInt(a, "duration_ms"); got != 41 {
		t.Errorf("duration=%d", got)
	}
	if got := cxStr(a, "output"); got != "apply_patch verification failed: missing" {
		t.Errorf("failure=%q", got)
	}
}

func TestHistoryCodexWrappedPatch(t *testing.T) {
	const patch = "*** Begin Patch\n*** Add File: note.txt\n+literal\n*** End Patch"
	const item = `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"edit","status":"completed","changes":{"note.txt":{"type":"add"}},"stdout":"ok"}}}`
	for _, tail := range []string{" )", `.replace("literal","other"))`} {
		script := "await tools.apply_patch(" + jsonText(patch) + tail
		call := `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"outer","name":"exec","input":` + jsonText(script) + `}}`
		a := codexLiveResults(t, call, item)["edit"]
		literal := tail == " )"
		if (cxStr(a, "arguments") == patch) != literal {
			t.Errorf("wrong literal match for %q", tail)
		}
		p := newCodexHistoryParser("sess", false, false, func(agents.HistorySegment) error { return nil })
		var parsed *codexPatchLiteral
		for i, line := range []string{call, item, strings.Replace(item, `"edit"`, `"second"`, 1)} {
			if err := p.handleLine([]byte(line), 0); err != nil {
				t.Fatal(err)
			}
			if i == 1 {
				parsed = p.pendingCalls["outer"].Patch
			}
		}
		if parsed == nil || parsed != p.pendingCalls["outer"].Patch {
			t.Error("wrapper was not cached")
		}
		want := len(script) + 2*len("ok")
		if !literal {
			want += 2 * len("*** Begin Patch\n*** Add File: note.txt\n*** End Patch")
		}
		if got := p.bytes.Snapshot("").ToolsBytes; got != int64(want) {
			t.Errorf("%s bytes=%d want %d", tail, got, want)
		}
	}
}

func TestHistoryCodexPatchItemClock(t *testing.T) {
	const call = `{"timestamp":"2026-12-17T10:00:00Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"direct","name":"apply_patch","input":"patch"}}`
	const failed = `{"timestamp":"2026-12-17T10:00:00.010Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"direct","output":"apply_patch verification failed: missing"}}`
	got := codexLiveResults(t, call, failed)["direct"]
	if cxBoolTrue(got, "success") || cxInt(got, "duration_ms") != 0 || cxStr(got, "output") != "apply_patch verification failed: missing" {
		t.Errorf("failed verification: %v", got)
	}
	for _, id := range []string{"direct", "wrapped"} {
		item := fmt.Sprintf(`{"timestamp":"2026-12-17T10:00:00.031Z","type":"event_msg","payload":{"type":"item_completed","started_at_ms":1000,"completed_at_ms":1021,"item":{"type":"FileChange","id":%q,"status":"completed","stdout":"done"}}}`, id)
		start := call
		if id == "wrapped" {
			start = strings.Replace(call, "apply_patch", "exec", 1)
		}
		got := codexLiveResults(t, start, item)[id]
		if cxInt(got, "duration_ms") != 21 {
			t.Errorf("%s duration=%d", id, cxInt(got, "duration_ms"))
		}
	}
}

func TestHistoryCodexWrappedMCP(t *testing.T) {
	const start = `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"outer","name":"exec","input":"text(await tools.mcp__orchard__plume({}))"}}`
	const end = `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"outer","output":"Script completed"}}`
	for _, tc := range []struct{ status, content, text string }{
		{"completed", `"result":{"content":[{"type":"text","text":"opal\npearl"},{"type":"text","text":"ruby"}]}`, "opal\npearl\nruby"},
		{"failed", `"error":{"message":"MCP tool call cancelled"}`, "MCP tool call cancelled"},
	} {
		item := fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","started_at_ms":1000,"completed_at_ms":1002,"item":{"type":"McpToolCall","id":"inner","server":"orchard","tool":"plume","arguments":{},"status":%q,%s}}}`, tc.status, tc.content)
		results := codexLiveResults(t, start, item, end)
		a := results["inner"]
		if len(results) != 2 || cxStr(a, "tool_name") != "plume" || cxStr(a, "mcp_server") != "orchard" || cxStr(a, "tool_namespace") != "mcp__orchard" || cxBoolTrue(a, "success") != (tc.status == "completed") || cxStr(a, "output") != "Wall time: 0.0020 seconds\nOutput:\n"+tc.text {
			t.Errorf("%s: %v", tc.status, a)
		}
	}
}

func TestHistoryCodexMixedWrapper(t *testing.T) {
	a := initCodexOriginRepo(t, "alpha", "https://github.com/fruit/alpha.git")
	b := initCodexOriginRepo(t, "beta", "https://github.com/fruit/beta.git")
	meta := `{"type":"session_meta","payload":{"cwd":` + jsonText(a) + `}}`
	const start = `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"outer","name":"exec","input":"command"}}`
	const end = `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"outer","output":"WRAPPER_MARKER"}}`
	item := func(id, cwd string) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":%q,"cwd":%s,"command":["cat"],"aggregated_output":"inner"}}}`, id, jsonText(cwd))
	}
	for _, items := range [][]string{
		{item("one", a), item("two", b)}, {item("one", b), item("two", a)}, {item("one", fileURL(a)+"?bad")}, {strings.Replace(start, "outer", "parallel", 1), item("one", b)},
	} {
		lines := append([]string{meta, start}, items...)
		results := codexLiveResults(t, append(lines, end, strings.Replace(start, "outer", "next", 1), strings.Replace(end, "outer", "next", 1))...)
		if results["outer"] != nil || results["next"] == nil {
			t.Errorf("wrong wrapper admission for %q", items)
		}
	}
}

func TestHistoryCodexForeignPatchPaths(t *testing.T) {
	a := initCodexOriginRepo(t, "alpha", "https://github.com/fruit/alpha.git")
	b := initCodexOriginRepo(t, "beta", "https://github.com/fruit/beta.git")
	meta := `{"type":"session_meta","payload":{"cwd":` + jsonText(a) + `}}`
	item := fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"edit","status":"completed","cwd":%s,"changes":{%s:{"type":"update","move_path":%s},%s:{"type":"add"}}}}}`, jsonText(fileURL(b)), jsonText(filepath.Join(b, "note.txt")), jsonText(filepath.Join(b, "moved.txt")), jsonText(filepath.Join(a, "private.txt")))
	got := codexLiveResults(t, meta, item)["edit"]
	if args := cxStr(got, "arguments"); args != "*** Begin Patch\n*** Update File: note.txt\n*** Move to: moved.txt\n*** End Patch" {
		t.Fatalf("patch headers under B = %q", args)
	}
}

func TestHistoryCodexForeignWrapperInterleaving(t *testing.T) {
	a := initCodexOriginRepo(t, "alpha", "https://github.com/fruit/alpha.git")
	b := initCodexOriginRepo(t, "beta", "https://github.com/fruit/beta.git")
	meta := `{"type":"session_meta","payload":{"cwd":` + jsonText(a) + `}}`
	const start = `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"outer","name":"exec","input":"script"}}`
	const mcp = `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"local","server":"orchard","tool":"plume","arguments":{},"status":"completed","result":{"content":[{"type":"text","text":"A_TEXT"}]}}}}`
	const usage = `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":19},"last_token_usage":{"input_tokens":15,"output_tokens":4,"total_tokens":19}}}}`
	const printed = "Script completed\nWall time 0.1 seconds\nOutput:\n\n" + `{"chunk_id":"a12345","wall_time_seconds":0.125,"exit_code":0,"original_token_count":2,"output":"B_TEXT"}`
	end := `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"outer","output":` + jsonText(printed) + `}}`
	cmd := strings.Replace(shortCommand("inner", "B_TEXT"), `"id":"inner"`, `"id":"inner","cwd":`+jsonText(fileURL(b)), 1)
	t.Run("separate wrappers", func(t *testing.T) {
		next := strings.Replace(start, "outer", "next", 1)
		done := strings.Replace(end, "outer", "next", 1)
		done = strings.Replace(done, "B_TEXT", "A_TEXT", 1)
		lines := []string{meta, start, cmd, end, next, mcp, done}
		segs, _ := readCodexLines(t, lines)
		seen := 0
		for _, seg := range segs {
			for _, lr := range seg.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
				switch cxStr(lr.Attributes, "call_id") {
				case "local", "next":
					seen++
					if seg.Cwd != a {
						t.Error("second wrapper inherited the first directory")
					}
				}
			}
		}
		if seen != 2 {
			t.Errorf("second wrapper results = %d", seen)
		}
	})
	for _, tc := range []struct {
		name        string
		items       []string
		otherResult string
	}{
		{"MCP first", []string{mcp, cmd}, "local"},
		{"usage in between", []string{cmd, usage}, "outer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := append([]string{meta, start}, tc.items...)
			lines = append(lines, end)
			results := codexLiveResults(t, lines...)
			if len(results) != 2 || results["inner"] == nil || results[tc.otherResult] == nil {
				t.Fatalf("unexpected results %v", results)
			}
			segs, _ := readCodexLines(t, lines)
			starts, calls := 0, 0
			for _, seg := range segs {
				for _, lr := range seg.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
					attrs := lr.Attributes
					want := a
					switch cxStr(attrs, "event.name") {
					case "codex.conversation_starts":
						starts++
					case "codex.tool_result":
						if cxStr(attrs, "call_id") != "local" {
							want = b
						}
					case "codex.sse_event":
						calls++
						if cxInt(attrs, "tool_token_count") != 19 || cxInt(attrs, semconv.TermaContextBreakdownToolsBytesKey) != int64(len("script")+len(`{"cmd":"print ok"}`)+len("B_TEXT")) {
							t.Errorf("usage=%v", attrs)
						}
					}
					if seg.Cwd != want {
						t.Errorf("record in %q instead of %q", seg.Cwd, want)
					}
				}
			}
			if starts != 1 {
				t.Errorf("starts=%d", starts)
			}
			if tc.otherResult == "outer" {
				if calls != 1 || cxStr(results["inner"], "output") != "Wall time: 0.1250 seconds\nProcess exited with code 0\nOutput:\nB_TEXT" {
					t.Errorf("calls=%d output=%q", calls, cxStr(results["inner"], "output"))
				}
			} else if cxStr(results["local"], "output") != "A_TEXT" {
				t.Error("lost local MCP text")
			}
		})
	}
}

func TestHistoryCodexPatchWallTime(t *testing.T) {
	for _, tc := range []struct {
		ms   int
		want string
	}{{49, "0"}, {50, "0.1"}, {57, "0.1"}, {64, "0.1"}, {95, "0.1"}, {150, "0.2"}, {1000, "1"}} {
		line := fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","started_at_ms":1000,"completed_at_ms":%d,"item":{"type":"FileChange","id":"edit","status":"completed","stdout":"done"}}}`, 1000+tc.ms)
		got := codexLiveResults(t, line)["edit"]
		want := "Exit code: 0\nWall time: " + tc.want + " seconds\nOutput:\ndone"
		if out := cxStr(got, "output"); out != want || cxInt(got, "duration_ms") != int64(tc.ms) {
			t.Errorf("%d ms: got %q want %q", tc.ms, out, want)
		}
	}
}
