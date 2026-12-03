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
		{"P1A turn A's late request before turn B's next step", func(j *fxJournal, other string) {
			fxTurnB(j, other)
			fxReq(j, "i1", "p1", "call_0", "A-CMD")
			j.turn("i2")
			j.tool("call_0", "bash", map[string]any{"command": "B-CMD"}, untaggedDone("B-OUT"))
		}, []fxToolRow{{"A", "A-CMD", ""}, {"B", "B-CMD", "B-OUT"}}},
		{"P1B turn A's late request after turn B's request", func(j *fxJournal, other string) {
			fxTurnB(j, other)
			fxReq(j, "i2", "p2", "call_0", "B-CMD")
			fxReq(j, "i1", "p1", "call_0", "A-CMD")
			j.tool("call_0", "bash", map[string]any{"command": "B-CMD"}, untaggedDone("B-OUT"))
		}, []fxToolRow{{"A", "A-CMD", ""}, {"B", "B-CMD", ""}}},
		{"P3 untagged completion while turn A runs the id and turn B just requested it", func(j *fxJournal, other string) {
			fxReq(j, "i1", "p1", "call_0", "A-CMD")
			j.tool("call_0", "bash", map[string]any{"command": "A-CMD"}, nil)
			fxTurnB(j, other)
			fxReq(j, "i2", "p2", "call_0", "B-CMD")
			j.ev("tool.execution_complete", untaggedDone("B-OUT"))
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

func TestCopilotHistoryTaggedPermissionFindsItsTurnAfterReuse(t *testing.T) {
	home := fxHome(t)
	cwd, other := t.TempDir(), t.TempDir()
	j := fxBasic(cwd)
	fxReq(j, "i1", "p1", "call_0", "A-CMD")
	j.tool("call_0", "bash", map[string]any{"command": "A-CMD"}, nil)
	fxTurnB(j, other)
	fxReq(j, "i2", "p2", "call_0", "B-CMD")
	j.tool("call_0", "bash", map[string]any{"command": "B-CMD"}, map[string]any{"success": true, "interactionId": "i2"})
	j.ev("permission.completed", map[string]any{"toolCallId": "call_0", "interactionId": "i1", "result": map[string]any{"kind": "denied-interactively-by-user"}})
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 2 {
		t.Fatalf("segments %d (%v)", len(segs), err)
	}
	for i, want := range []string{"denied", ""} {
		tools := fxNamed(fxSpans(segs[i]), "execute_tool")
		if len(tools) != 1 || fxStr(tools[0].GetAttributes(), "error.type") != want {
			t.Errorf("turn %d tools = %v, want error.type %q", i+1, tools, want)
		}
	}
}

func TestCopilotHistoryReusedLaunchIDKeepsTheSubagentOnItsTurn(t *testing.T) {
	home := fxHome(t)
	cwd, other := t.TempDir(), t.TempDir()
	j := fxBasic(cwd)
	j.reply("i1", "p1", "launch", "", []map[string]any{{"toolCallId": "call_0", "name": "task", "arguments": map[string]any{"mode": "background"}}})
	j.tool("call_0", "task", map[string]any{"mode": "background"}, map[string]any{"success": true, "interactionId": "i1"})
	j.ev("subagent.started", map[string]any{"toolCallId": "call_0", "agentName": "explore", "agentType": "explore"}, fxAgent("bg"))
	fxTurnB(j, other)
	fxReq(j, "i2", "p2", "call_0", "B-CMD")
	j.tool("call_0", "bash", map[string]any{"command": "B-CMD"}, map[string]any{"success": true, "interactionId": "i2"})
	j.usage("ephemeral", 1, "sub-1", "sub-agent", 7, 1, fxAgent("bg")).reply("", "", "sub-1", "SUB-REPLY", nil, fxAgent("bg"))
	j.tool("sub-edit", "edit", map[string]any{"path": cwd + "/sub.go"}, map[string]any{"success": true, "result": map[string]any{"content": "SUB-OUT"}}, fxAgent("bg"))
	j.ev("subagent.completed", map[string]any{"toolCallId": "call_0", "durationMs": 100}, fxAgent("bg"))
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 2 {
		t.Fatalf("segments %d (%v)", len(segs), err)
	}
	a, b := fxSpans(segs[0]), fxSpans(segs[1])
	if len(b) != 3 || len(fxNamed(b, "invoke_agent explore")) != 0 || len(fxLogs(segs[1])) != 0 {
		t.Errorf("turn B carries %d spans (%d subagent runs) and %d files records, want its invoke, chat and own bash only", len(b), len(fxNamed(b, "invoke_agent explore")), len(fxLogs(segs[1])))
	}
	runs := fxNamed(a, "invoke_agent explore")
	task := fxToolSpan(t, a, "call_0")
	if len(runs) != 1 || string(runs[0].GetParentSpanId()) != string(task.GetSpanId()) || fxStr(task.GetAttributes(), "gen_ai.tool.name") != "task" {
		t.Fatalf("subagent runs on turn A = %v, want one under turn A's task", runs)
	}
	sub := fxToolSpan(t, a, "sub-edit")
	if string(sub.GetParentSpanId()) != string(runs[0].GetSpanId()) || len(fxEvents(fxLogs(segs[0]), "terma.files.touched")) != 1 {
		t.Errorf("subagent edit not under its run on turn A, or its files left turn A")
	}
	var subChats int
	for _, c := range fxNamed(a, "chat") {
		if fxStr(c.GetAttributes(), "github.copilot.initiator") == "sub-agent" && string(c.GetParentSpanId()) == string(runs[0].GetSpanId()) {
			subChats++
		}
	}
	if subChats != 1 {
		t.Errorf("subagent chats under the run on turn A = %d, want 1", subChats)
	}
}

func TestCopilotHistoryReusedAPICallIDKeepsUsageOnItsTurn(t *testing.T) {
	home := fxHome(t)
	cwd, other := t.TempDir(), t.TempDir()
	j := fxBasic(cwd).usage(fxSession, 2, "call_X", "user", 50, 1)
	fxTurnB(j, other)
	j.usage(fxSession, 3, "call_X", "user", 70, 1).reply("i2", "p2", "call_X", "B-REPLY", nil)
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 2 {
		t.Fatalf("segments %d (%v)", len(segs), err)
	}
	for i, want := range [][]int64{{50, 100}, {70}} {
		var got []int64
		for _, c := range fxNamed(fxSpans(segs[i]), "chat") {
			v, _ := fxAttr(c.GetAttributes(), "gen_ai.usage.input_tokens")
			got = append(got, v.GetIntValue())
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("turn %d chat input tokens = %v, want %v", i+1, got, want)
		}
	}
}
