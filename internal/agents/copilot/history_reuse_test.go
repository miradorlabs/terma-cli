package copilot

import (
	"slices"
	"strings"
	"testing"
)

type fxToolRow struct{ turn, cmd, result string }

func fxToolRows(t *testing.T, build func(j *fxJournal, other string)) []fxToolRow {
	t.Helper()
	home := fxHome(t)
	cwd, other := t.TempDir(), t.TempDir()
	j := fxBasic(cwd)
	build(j, other)
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 2 {
		t.Fatalf("segments %d (%v)", len(segs), err)
	}
	var rows []fxToolRow
	for i, s := range segs {
		for _, sp := range fxNamed(fxSpans(s), "execute_tool") {
			rows = append(rows, fxToolRow{turn: []string{"A", "B"}[i], cmd: fxStr(sp.GetAttributes(), "github.copilot.tool.parameters.command"),
				result: fxStr(sp.GetAttributes(), "gen_ai.tool.call.result")})
		}
	}
	return rows
}

func fxReq(j *fxJournal, inter, origin, call, cmd string) {
	j.reply(inter, origin, call+"-"+cmd, "", []map[string]any{{"toolCallId": call, "name": "bash", "arguments": map[string]any{"command": cmd}}})
}

func fxTurnB(j *fxJournal, other string) {
	j.git(other, "beta/other", "github.com").user("i2", "p2", "TWO").turn("i2")
}

func TestCopilotHistoryReusedToolIDsNeverCrossTurns(t *testing.T) {
	untaggedDone := func(result string) map[string]any {
		return map[string]any{"toolCallId": "call_0", "toolName": "bash", "success": true, "result": map[string]any{"content": result}}
	}
	for _, tc := range []struct {
		name  string
		build func(j *fxJournal, other string)
		want  []fxToolRow
	}{
		{"1A untagged completion after turn A's tool completed", func(j *fxJournal, other string) {
			fxReq(j, "i1", "p1", "call_0", "A-CMD")
			j.tool("call_0", "bash", map[string]any{"command": "A-CMD"}, map[string]any{"success": true, "interactionId": "i1", "result": map[string]any{"content": "A-OUT"}})
			fxTurnB(j, other)
			j.ev("tool.execution_complete", untaggedDone("B-OUT"))
		}, []fxToolRow{{"A", "A-CMD", "A-OUT"}}},
		{"1A untagged completion while turn A's request never started", func(j *fxJournal, other string) {
			fxReq(j, "i1", "p1", "call_0", "A-CMD")
			fxTurnB(j, other)
			j.ev("tool.execution_complete", untaggedDone("B-OUT"))
		}, []fxToolRow{{"A", "A-CMD", ""}}},
		{"1B late untagged completion while both turns hold unstarted requests", func(j *fxJournal, other string) {
			fxReq(j, "i1", "p1", "call_0", "A-CMD")
			fxTurnB(j, other)
			fxReq(j, "i2", "p2", "call_0", "B-CMD")
			j.ev("tool.execution_complete", untaggedDone("LATE-A-OUT"))
		}, []fxToolRow{{"A", "A-CMD", ""}, {"B", "B-CMD", ""}}},
		{"2 untagged completion with a name while both turns run the id", func(j *fxJournal, other string) {
			fxReq(j, "i1", "p1", "call_0", "A-CMD")
			j.tool("call_0", "bash", map[string]any{"command": "A-CMD"}, nil)
			fxTurnB(j, other)
			fxReq(j, "i2", "p2", "call_0", "B-CMD")
			j.tool("call_0", "bash", map[string]any{"command": "B-CMD"}, nil)
			j.ev("tool.execution_complete", untaggedDone("WHOSE-OUT"))
		}, []fxToolRow{{"A", "A-CMD", ""}, {"B", "B-CMD", ""}}},
		{"3A turn A's tagged start after turn B's request", func(j *fxJournal, other string) {
			fxTurnB(j, other)
			fxReq(j, "i2", "p2", "call_0", "B-CMD")
			j.ev("tool.execution_start", map[string]any{"toolCallId": "call_0", "toolName": "bash", "interactionId": "i1", "arguments": map[string]any{"command": "A-CMD"}})
		}, []fxToolRow{{"A", "A-CMD", ""}, {"B", "B-CMD", ""}}},
		{"3B untagged start after re-entering turn A", func(j *fxJournal, other string) {
			fxTurnB(j, other)
			fxReq(j, "i2", "p2", "call_0", "B-CMD")
			j.turn("i1")
			j.ev("tool.execution_start", map[string]any{"toolCallId": "call_0", "toolName": "bash", "arguments": map[string]any{"command": "A-CMD"}})
		}, []fxToolRow{{"A", "A-CMD", ""}, {"B", "B-CMD", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := fxToolRows(t, tc.build)
			slices.SortStableFunc(got, func(a, b fxToolRow) int { return strings.Compare(a.turn, b.turn) })
			if !slices.Equal(got, tc.want) {
				t.Errorf("tools = %+v, want %+v", got, tc.want)
			}
		})
	}
}
