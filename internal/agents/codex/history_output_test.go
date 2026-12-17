package codex

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/proto"
)

func codexLiveResults(t *testing.T, lines ...string) map[string][]*commonpb.KeyValue {
	t.Helper()
	path := writeCodexRollout(t, t.TempDir(), "rollout-results.jsonl", strings.Join(lines, "\n"), 0600)
	file := agents.HistoryFile{SessionID: "sess-orphan", Path: path}
	if !slices.Equal(readCodexShapes(t, file, false, true), readCodexShapes(t, file, false, false)) {
		t.Fatal("scan differs from full read")
	}
	segs, _ := readCodexLines(t, lines)
	results := map[string][]*commonpb.KeyValue{}
	for _, seg := range segs {
		for _, lr := range seg.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
			a := lr.Attributes
			if cxStr(a, "event.name") != "codex.tool_result" {
				continue
			}
			id := cxStr(a, "call_id")
			if results[id] != nil {
				t.Fatalf("duplicate %s", id)
			}
			results[id] = a
		}
	}
	return results
}

func TestHistoryCodexLiveCommandUnifiedExecStartupSucceedsAndHeaderReportsNonzeroExit(t *testing.T) {
	const printed = `{"chunk_id":"326f74","wall_time_seconds":0.000010148,"exit_code":7,"original_token_count":4,"output":"FAILURE_FIG_27\n"}`
	const wrapper = "Script completed\nWall time 0.0 seconds\nOutput:\n"
	results := codexLiveResults(t,
		`{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"outer","name":"exec","input":"text(await tools.exec_command({cmd:\"python3 emit.py fail\"}))\n"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"inner","source":"unified_exec_startup","command":["/bin/bash","-lc","python3 emit.py fail"],"status":"failed","aggregated_output":"FAILURE_FIG_27\n","exit_code":7,"duration":{"secs":0,"nanos":12121}}}}`,
		fmt.Sprintf(`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"outer","output":[{"type":"input_text","text":%s},{"type":"input_text","text":%s}]}}`, jsonText(wrapper), jsonText(printed)),
		`{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"fail","name":"exec","input":"throw Error()"}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"fail","output":[{"text":"Script failed\nWall time 0.0 seconds\nOutput:\n"},{"text":"Script error:"}]}}`)
	inner, outer := results["inner"], results["outer"]
	if got := cxStr(inner, "arguments"); got != `{"cmd":"python3 emit.py fail"}` {
		t.Errorf("arguments=%s", got)
	}
	if got := cxStr(inner, "output"); got != "Chunk ID: 326f74\nWall time: 0.0000 seconds\nProcess exited with code 7\nOriginal token count: 4\nOutput:\nFAILURE_FIG_27\n" {
		t.Errorf("command output=%q", got)
	}
	if got := cxStr(outer, "output"); got != wrapper+"\n"+printed {
		t.Errorf("wrapper output=%q", got)
	}
	if len(results) != 3 || !cxBoolTrue(inner, "success") || !cxBoolTrue(outer, "success") || cxBoolTrue(results["fail"], "success") {
		t.Error("expected exit 7 in header, completed wrapper and failed script")
	}
	t.Logf("command=%s command bytes=%d wrapper bytes=%d wrapper success=%t script failure=%t", cxStr(inner, "arguments"), len(cxStr(inner, "output")), len(cxStr(outer, "output")), cxBoolTrue(outer, "success"), !cxBoolTrue(results["fail"], "success"))
}

func TestHistoryCodexLivePatch(t *testing.T) {
	const patch = "*** Begin Patch\n*** Update File: note.txt\n@@\n-seed=CYAN_WREN\n+seed=GOLD_WREN\n*** Add File: nest.txt\n+ROSE_NEST\n*** End Patch"
	const summary = "Success. Updated the following files:\nA nest.txt\nM note.txt\n"
	cwd := workPath("repo")
	item := fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"turn","item":{"type":"FileChange","id":"edit","status":"completed","changes":{%s:{"type":"update","unified_diff":"UNSENT_CONTEXT"},%s:{"type":"add","content":"ROSE_NEST\n"}},"stdout":%s,"stderr":""}}}`, jsonText(filepath.Join(cwd, "note.txt")), jsonText(filepath.Join(cwd, "nest.txt")), jsonText(summary))
	lines := []string{
		`{"type":"turn_context","payload":{"turn_id":"turn","cwd":` + jsonText(cwd) + `}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"outer","name":"exec","input":` + jsonText("text(await tools.apply_patch(`"+patch+"`))\n") + `}}`, item, item,
		`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"outer","output":[{"text":"Script completed\nWall time 0.1 seconds\nOutput:\n"},{"text":"{}"}]}}`}
	results := codexLiveResults(t, lines...)
	a := results["edit"]
	if len(results) != 2 || cxStr(a, "tool_name") != "apply_patch" || !cxBoolTrue(a, "success") || cxStr(a, "arguments") != patch || cxStr(a, "output") != "Exit code: 0\nWall time: 0 seconds\nOutput:\n"+summary {
		t.Fatalf("patch record=%v", a)
	}
	t.Logf("apply_patch argument bytes=%d result bytes=%d", len(cxStr(a, "arguments")), len(cxStr(a, "output")))
	f := relay.NewContentFilter([]shape.Capturer{Agent{}})
	segs, _ := readCodexLines(t, lines)
	for _, tools := range []bool{true, false} {
		logs := proto.CloneOf(segs[0].NativeLogs)
		f.FilterLogs(logs, !tools, tools)
		wire, _ := proto.Marshal(logs)
		for _, s := range []string{"GOLD_WREN", "nest.txt", "Success. Updated"} {
			if strings.Contains(string(wire), s) != tools {
				t.Fatalf("tools=%t wrong visibility for %q", tools, s)
			}
		}
		if strings.Contains(string(wire), "UNSENT_CONTEXT") {
			t.Fatal("leaked unrequested diff context")
		}
	}
	fallback := codexLiveResults(t, lines[0], item)["edit"]
	if got := cxStr(fallback, "arguments"); got != "*** Begin Patch\n*** Add File: nest.txt\n*** Update File: note.txt\n*** End Patch" {
		t.Errorf("fallback patch=%q", got)
	}
	if got := codexLiveResults(t, lines[0], `{"type":"turn_context","payload":{"turn_id":"new","cwd":`+jsonText(workPath("other"))+`}}`, item); len(got) != 0 {
		t.Fatal("late patch went to new repository")
	}
}

func TestHistoryCodexLivePreview(t *testing.T) {
	const header = "Wall time: 0.1250 seconds\nProcess exited with code 0\nOutput:\n"
	const notice = "\n[... telemetry preview truncated ...]"
	for _, end := range []string{"", "x", "xx", "雪"} {
		body := strings.Repeat("b", 16383-len(header)) + end
		got := codexLiveResults(t, `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"cmd","command":["/bin/zsh","-lc","print ok"],"duration":{"secs":0,"nanos":125000000},"exit_code":0,"aggregated_output":`+jsonText(body)+`}}}`)["cmd"]
		want := header + body
		cut := len(want) > 16384
		if cut {
			want = strings.ToValidUTF8(want[:16384], "") + notice
		}
		if text := cxStr(got, "output"); text != want {
			t.Errorf("input=%d got %d bytes want %d", len(body), len(text), len(want))
		}
		if !slices.ContainsFunc(got, func(k *commonpb.KeyValue) bool { return k.Key == "output_truncated" && k.Value.GetBoolValue() == cut }) {
			t.Errorf("missing output_truncated=%t", cut)
		}
		t.Logf("header+body=%d sent=%d cut=%t", len(header+body), len(cxStr(got, "output")), cxBoolTrue(got, "output_truncated"))
	}
}

func TestHistoryCodexDirectPatch(t *testing.T) {
	const patch = "*** Begin Patch\n*** Delete File: old.txt\n*** End Patch"
	result := codexLiveResults(t,
		`{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"direct","name":"apply_patch","input":`+jsonText(patch)+`}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"direct","status":"failed","changes":{"old.txt":{"type":"delete","content":"UNSENT"}},"stderr":"patch failed"}}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"direct","output":"duplicate"}}`)
	a := result["direct"]
	if len(result) != 1 || cxBoolTrue(a, "success") || cxStr(a, "arguments") != patch || cxStr(a, "output") != "Exit code: 1\nWall time: 0 seconds\nOutput:\npatch failed" {
		t.Fatal("expected one failed patch without deleted contents")
	}
}

func TestHistoryCodexLiveWrapperCut(t *testing.T) {
	const header = "Script completed\nWall time 0.0 seconds\nOutput:\n"
	for _, n := range []int{16336, 16337} {
		text := strings.Repeat("b", n)
		a := codexLiveResults(t,
			`{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"exec","name":"exec","input":"text(body)"}}`,
			fmt.Sprintf(`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"exec","output":[{"text":%s},{"text":%s}]}}`, jsonText(header), jsonText(text)))["exec"]
		want := header + "\n" + text[:16336]
		if n > 16336 {
			want += "\n[... telemetry preview truncated ...]"
		}
		if cxStr(a, "output") != want || cxBoolTrue(a, "output_truncated") != (n > 16336) {
			t.Errorf("incorrect wrapper preview for %d bytes", n)
		}
	}
}

func TestHistoryCodexPatchBytesCountedOnce(t *testing.T) {
	const patch = "*** Begin Patch\n*** Add File: note.txt\n*** End Patch"
	const body = "added ☃"
	const item = `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"edit","status":"completed","changes":{"note.txt":{"type":"add"}},"stdout":"added ☃"}}}`
	for _, direct := range []bool{true, false} {
		p := newCodexHistoryParser("sess", false, false, func(agents.HistorySegment) error { return nil })
		if direct {
			call := fmt.Sprintf(`{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"edit","name":"apply_patch","input":%s}}`, jsonText(patch))
			if err := p.handleLine([]byte(call), 0); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := p.handleLine([]byte(item), 0); err != nil {
				t.Fatal(err)
			}
		}
		if got, want := p.bytes.Snapshot("").ToolsBytes, int64(len(patch)+len(body)); got != want {
			t.Errorf("direct=%t got %d bytes want %d", direct, got, want)
		}
	}
}
