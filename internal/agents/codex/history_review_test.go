package codex

import (
	"fmt"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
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
