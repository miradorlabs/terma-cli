package codex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func readCodexLines(t *testing.T, lines []string) ([]agents.HistorySegment, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rollout-orphan.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var segs []agents.HistorySegment
	var wire strings.Builder
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "codex", SessionID: "sess-orphan", Path: path,
	}, agents.HistoryReadOptions{}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		b, _ := proto.Marshal(seg.NativeLogs)
		wire.Write(b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return segs, wire.String()
}

func TestCodexOutputWithNoKnownCallIsDropped(t *testing.T) {
	t.Parallel()
	_, wire := readCodexLines(t, []string{
		`{"timestamp":"2026-10-03T10:00:00Z","type":"session_meta","payload":{"id":"sess-orphan","cwd":` + jsonText(workPath("repo-a")) + `}}`,
		`{"timestamp":"2026-10-03T10:00:01Z","type":"response_item","payload":{"type":"function_call","call_id":"call-1","name":"shell","arguments":"{\"cmd\":\"echo hi\"}"}}`,
		`{"timestamp":"2026-10-03T10:00:02Z","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t1"}}`,
		`{"timestamp":"2026-10-03T11:00:00Z","type":"turn_context","payload":{"turn_id":"t2","cwd":` + jsonText(workPath("repo-b")) + `}}`,
		`{"timestamp":"2026-10-03T11:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-1","output":"LATE_ORG_A_OUTPUT"}}`,
		`{"timestamp":"2026-10-03T11:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-never","output":"ORPHAN_OUTPUT"}}`,
		`{"timestamp":"2026-10-03T11:00:03Z","type":"event_msg","payload":{"type":"user_message","message":"work in repo b"}}`,
	})
	if strings.Contains(wire, "LATE_ORG_A_OUTPUT") {
		t.Errorf("an output after an aborted turn and a cwd change was emitted")
	}
	if strings.Contains(wire, "ORPHAN_OUTPUT") {
		t.Errorf("an output whose call was never seen was emitted")
	}
	if !strings.Contains(wire, "work in repo b") {
		t.Errorf("the prompt in repo b is missing")
	}
}

func TestCodexOutputAfterBoundedFlushIsKept(t *testing.T) {
	t.Parallel()
	lines := []string{
		`{"timestamp":"2026-10-03T10:00:00Z","type":"session_meta","payload":{"id":"sess-orphan","cwd":` + jsonText(workPath("repo-a")) + `}}`,
		`{"timestamp":"2026-10-03T10:00:01Z","type":"response_item","payload":{"type":"function_call","call_id":"call-long","name":"shell","arguments":"{\"cmd\":\"echo hi\"}"}}`,
	}
	t0 := time.Date(2026, 10, 3, 10, 0, 2, 0, time.UTC)
	for i := range 270 {
		lines = append(lines, fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":"msg-%d"}}`, t0.Add(time.Duration(i)*time.Second).Format(time.RFC3339), i))
	}
	lines = append(lines, `{"timestamp":"2026-10-03T11:00:00Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-long","output":"KEPT_LONG_OUTPUT"}}`)
	segs, wire := readCodexLines(t, lines)
	if len(segs) < 2 {
		t.Fatalf("got %d segments, want the bounded flush to split the session", len(segs))
	}
	if !strings.Contains(wire, "KEPT_LONG_OUTPUT") {
		t.Errorf("an output after the bounded flush was dropped")
	}
}

func TestCodexRetiresCallsAcrossTurnBoundaries(t *testing.T) {
	for _, end := range []string{"turn_aborted", "task_complete", "turn_complete"} {
		for _, scan := range []bool{true, false} {
			lines := []string{codexMetaLine("child", "")}
			for i := range 258 {
				lines = append(lines, fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call","call_id":"call-%d","name":"exec_command"}}`, i))
			}
			lines = append(lines,
				fmt.Sprintf(`{"type":"event_msg","payload":{"type":%q}}`, end),
				`{"type":"turn_context","payload":{"cwd":"/work/b"}}`,
				`{"type":"event_msg","payload":{"type":"turn_started","turn_id":"next"}}`,
				`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"call-0","command":["secret"],"formatted_output":"private"}}}`,
				`{"type":"event_msg","payload":{"type":"user_message","message":"keep"}}`)
			path := writeCodexRollout(t, t.TempDir(), "rollout-late.jsonl", strings.Join(lines, "\n"), 0600)
			segs := readCodexShapes(t, agents.HistoryFile{SessionID: "child", Path: path}, true, scan)
			if len(segs) != 1 || segs[0].RecordCount != 2 {
				t.Errorf("%s scan=%t unexpected history: %+v", end, scan, segs)
			}
		}
	}
}

func TestCodexDirectoryAliasCannotLoseOrigin(t *testing.T) {
	dir := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Skip(err)
	}
	for _, scan := range []bool{true, false} {
		for _, cwd := range []string{dir + "/", dir + "/.", alias} {
			p := newCodexHistoryParser("s", false, scan, func(agents.HistorySegment) error { return nil })
			if err := p.handleLine([]byte(`{"type":"session_meta","payload":{"cwd":`+jsonText(dir)+`,"git":{"repository_url":"private"}}}`), 0); err != nil {
				t.Fatal(err)
			}
			err := p.handleLine([]byte(`{"type":"turn_context","payload":{"cwd":`+jsonText(cwd)+`}}`), 0)
			if cwd == alias {
				if err == nil {
					t.Error("accepted an ambiguous alias")
				}
			} else if remote, _ := p.gitFor(p.cwd); err != nil || remote != "private" {
				t.Errorf("lost origin for %q: %q %v", cwd, remote, err)
			}
		}
	}
}

func TestCodexStandaloneCommandMustBelongToCurrentTurn(t *testing.T) {
	a, b := workPath("a"), workPath("b")
	turn := func(id, dir string) string {
		return jsonText(map[string]string{"turn_id": id, "cwd": dir})
	}
	for _, tc := range []struct {
		name, change, turn, cwd string
		keep                    bool
	}{
		{"matching native", turn("new", b), "new", b, true},
		{"wrong native", turn("new", b), "new", a, false},
		{"matching", turn("new", b), "new", fileURL(b), true},
		{"started before context", turn("new", b), "new", "", true},
		{"standalone", turn("new", b), "new", "", true},
		{"late", turn("new", b), "old", fileURL(a), false},
		{"wrong turn", turn("new", b), "old", "", false},
		{"wrong location", turn("new", b), "new", fileURL(a), false},
		{"untagged", turn("new", b), "", fileURL(a), false},
		{"no evidence", turn("new", b), "", "", false},
		{"same location", turn("new", a), "old", "", false},
		{"stale turn", jsonText(map[string]string{"cwd": b}), "old", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := []string{
				`{"type":"turn_context","payload":` + turn("old", a) + `}`,
				`{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"call-1","name":"exec","input":"command"}}`,
				`{"type":"turn_context","payload":` + tc.change + `}`,
				fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","turn_id":%q,"item":{"type":"CommandExecution","id":"exec-1","cwd":%q,"command":["command"],"formatted_output":"MARKER"}}}`, tc.turn, tc.cwd),
			}
			if tc.name == "started before context" {
				lines = slices.Insert(lines, 2, `{"type":"event_msg","payload":{"type":"task_started","turn_id":"new"}}`)
			}
			path := writeCodexRollout(t, t.TempDir(), "rollout-exec.jsonl", strings.Join(lines, "\n"), 0600)
			for _, scan := range []bool{true, false} {
				segs := readCodexShapes(t, agents.HistoryFile{SessionID: "s", Path: path}, false, scan)
				if tc.keep && (len(segs) != 1 || segs[0].RecordCount != 2) || !tc.keep && len(segs) != 0 {
					t.Errorf("scan=%t segment count=%d, keep=%t", scan, len(segs), tc.keep)
				}
			}
			if _, wire := readCodexLines(t, lines); strings.Contains(wire, "MARKER") != tc.keep {
				t.Errorf("result present=%t, want %t", !tc.keep, tc.keep)
			}
		})
	}
}

func TestCodexDelayedExecutionFromResumedRollout(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "codex_rollout_resumed.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fixture := strings.Split(strings.NewReplacer("{{ID}}", "child", "{{UNLISTED}}", "/work/a", "{{LISTED}}", "/work/b").Replace(string(raw)), "\n")
	late := fixture[14]
	for _, completion := range []string{late, strings.Replace(late, `"turn_id":"`+resumedTurn1+`",`, "", 1)} {
		lines := []string{fixture[0], fixture[1], fixture[7], fixture[12], fixture[21], fixture[22], fixture[24], fixture[28], completion, fixture[33], fixture[35]}
		path := writeCodexRollout(t, t.TempDir(), "rollout-resumed.jsonl", strings.Join(lines, "\n"), 0600)
		for _, scan := range []bool{true, false} {
			segs := readCodexShapes(t, agents.HistoryFile{SessionID: "child", Path: path}, false, scan)
			if len(segs) != 1 || segs[0].Cwd != "/work/b" || segs[0].RecordCount != 2 {
				t.Errorf("scan=%t segments=%+v", scan, segs)
			}
		}
		_, wire := readCodexLines(t, lines)
		if strings.Contains(wire, "UNLISTEDCODEX") || !strings.Contains(wire, "P8 LISTEDCODEX") {
			t.Error("expected only the second command")
		}
	}
}
