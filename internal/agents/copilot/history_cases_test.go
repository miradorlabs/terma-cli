package copilot

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

func fxToolSpan(t *testing.T, spans []*tracepb.Span, id string) *tracepb.Span {
	t.Helper()
	for _, sp := range spans {
		if fxStr(sp.GetAttributes(), "gen_ai.tool.call.id") == id {
			return sp
		}
	}
	t.Fatalf("no tool span %s", id)
	return nil
}

func TestCopilotHistoryToolsOutcomesAndTouchedFiles(t *testing.T) {
	home := fxHome(t)
	cwd := t.TempDir()
	big := strings.Repeat("Z", 40<<10)
	patch := "*** Begin Patch\n*** Update File: " + filepath.Join(cwd, "p.go") + "\n@@\n-a\n+b\n*** End Patch\n"
	j := fxBasic(cwd)
	j.tool("t-patch", "apply_patch", patch, map[string]any{"success": true, "result": map[string]any{"content": "applied"}})
	j.tool("t-sr", "str_replace", map[string]any{"path": filepath.Join(cwd, "sr.go"), "old_str": "a", "new_str": "b"}, map[string]any{"success": true})
	j.tool("t-view", "str_replace_editor", map[string]any{"command": "view", "path": filepath.Join(cwd, "v.go")}, map[string]any{"success": true})
	j.tool("t-big", "edit", map[string]any{"new_str": big, "old_str": "x", "path": filepath.Join(cwd, "big.go")}, map[string]any{"success": true})
	j.tool("t-fe", "create", map[string]any{"path": "ignored.go", "file_text": "x"}, map[string]any{"success": true, "fileEdits": []any{map[string]any{"path": filepath.Join(cwd, "fe.go"), "kind": "create"}}})
	j.tool("t-failed-edit", "edit", map[string]any{"path": filepath.Join(cwd, "no.go")}, map[string]any{"success": false, "error": map[string]any{"code": "failure", "message": "x"}})
	j.tool("t-bash", "bash", map[string]any{"command": "make test", "description": "d"}, map[string]any{"success": true, "shellExecution": map[string]any{"exitCode": 2}, "result": map[string]any{"content": "FAILED"}})
	j.tool("t-ps", "powershell", map[string]any{"command": "dir"}, map[string]any{"success": true, "result": map[string]any{"contents": []any{map[string]any{"type": "shell_exit", "exitCode": 0}}}})
	j.tool("t-orphan", "bash", map[string]any{"command": "sleep 99"}, nil)
	j.ev("tool.execution_start", map[string]any{"toolCallId": "t-mcp", "toolName": "github-mcp-server/get_issue", "mcpServerName": "github-mcp-server", "mcpToolName": "get_issue", "arguments": map[string]any{}})
	j.ev("permission.completed", map[string]any{"toolCallId": "t-mcp", "result": map[string]any{"kind": "denied-interactively-by-user"}})
	j.ev("tool.execution_complete", map[string]any{"toolCallId": "t-mcp", "success": false, "error": map[string]any{"code": "denied", "message": "no"}})
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil {
		t.Fatal(err)
	}
	spans, logs := fxAll(segs)
	if got := fxStr(fxToolSpan(t, spans, "t-patch").GetAttributes(), "gen_ai.tool.call.arguments"); got != patch {
		t.Errorf("apply_patch args = %q", got)
	}
	if got := fxStr(fxToolSpan(t, spans, "t-big").GetAttributes(), "gen_ai.tool.call.arguments"); len(got) > maxToolBytes || len(got) < maxToolBytes-8 {
		t.Errorf("edit args were not capped at 16 KiB: %d bytes", len(got))
	}
	for id, want := range map[string]string{"t-failed-edit": "failure", "t-orphan": "aborted", "t-mcp": "denied", "t-bash": "", "t-patch": ""} {
		sp := fxToolSpan(t, spans, id)
		if got := fxStr(sp.GetAttributes(), "error.type"); got != want || (want != "") != (sp.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_ERROR) {
			t.Errorf("%s error.type = %q (status %v), want %q", id, got, sp.GetStatus(), want)
		}
	}
	bash := fxToolSpan(t, spans, "t-bash").GetAttributes()
	if code, _ := fxAttr(bash, "process.exit.code"); code.GetIntValue() != 2 || fxStr(bash, "github.copilot.tool.parameters.command") != "make test" {
		t.Errorf("bash exit/command lost: %v", bash)
	}
	if code, ok := fxAttr(fxToolSpan(t, spans, "t-ps").GetAttributes(), "process.exit.code"); !ok || code.GetIntValue() != 0 {
		t.Error("powershell exit code from result contents lost")
	}
	mcp := fxToolSpan(t, spans, "t-mcp").GetAttributes()
	if fxStr(mcp, "github.copilot.tool.parameters.mcp_server_name") != "github-mcp-server" || fxStr(mcp, "github.copilot.tool.parameters.mcp_tool_name") != "get_issue" {
		t.Errorf("mcp attrs lost: %v", mcp)
	}
	var touched []string
	for _, lr := range fxEvents(logs, "terma.files.touched") {
		touched = append(touched, fxStr(lr.GetAttributes(), "gen_ai.tool.call.id")+"="+strings.Join(fxPaths(lr), ","))
	}
	want := []string{"t-patch=" + filepath.Join(cwd, "p.go"), "t-sr=" + filepath.Join(cwd, "sr.go"), "t-big=" + filepath.Join(cwd, "big.go"), "t-fe=" + filepath.Join(cwd, "fe.go")}
	if !slices.Equal(touched, want) {
		t.Errorf("files touched:\n got %q\nwant %q", touched, want)
	}
}

func TestCopilotHistoryReusedToolCallIDStaysOnItsOwnTurn(t *testing.T) {
	home := fxHome(t)
	cwd, other := t.TempDir(), t.TempDir()
	j := fxBasic(cwd)
	j.reply("i1", "p1", "c-a", "", []map[string]any{{"toolCallId": "toolu_001", "name": "bash", "arguments": map[string]any{"command": "A-CMD"}}})
	j.tool("toolu_001", "bash", map[string]any{"command": "A-CMD"}, nil)
	j.git(other, "beta/other", "github.com").user("i2", "p2", "TWO").turn("i2")
	j.reply("i2", "p2", "c-b", "", []map[string]any{{"toolCallId": "toolu_001", "name": "bash", "arguments": map[string]any{"command": "B-CMD"}}})
	j.tool("toolu_001", "bash", map[string]any{"command": "B-CMD"}, map[string]any{"success": true, "interactionId": "i2", "result": map[string]any{"content": "B-OUT"}})
	j.ev("tool.execution_complete", map[string]any{"toolCallId": "toolu_001", "success": true, "interactionId": "i1", "result": map[string]any{"content": "A-OUT"}})
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 2 {
		t.Fatalf("segments %d (%v)", len(segs), err)
	}
	for i, want := range []string{"A-CMD", "B-CMD"} {
		tools := fxNamed(fxSpans(segs[i]), "execute_tool")
		if len(tools) != 1 || fxStr(tools[0].GetAttributes(), "github.copilot.tool.parameters.command") != want ||
			fxStr(tools[0].GetAttributes(), "gen_ai.tool.call.result") != want[:1]+"-OUT" || fxStr(tools[0].GetAttributes(), "error.type") != "" {
			t.Errorf("turn %d tools = %v, want only %s", i+1, tools, want)
		}
	}
}

func TestCopilotHistoryInterruptedRequestKeepsItsOwnTurn(t *testing.T) {
	home := fxHome(t)
	cwd, other := t.TempDir(), t.TempDir()
	j := fxBasic(cwd)
	j.reply("i1", "p1", "c-a", "", []map[string]any{{"toolCallId": "call_0", "name": "bash", "arguments": map[string]any{"command": "A-CMD"}}})
	j.git(other, "beta/other", "github.com").user("i2", "p2", "TWO").turn("i2")
	j.reply("i2", "p2", "c-b", "", []map[string]any{{"toolCallId": "call_0", "name": "bash", "arguments": map[string]any{"command": "B-CMD"}}})
	j.tool("call_0", "bash", map[string]any{"command": "B-CMD"}, map[string]any{"success": true, "interactionId": "i2", "result": map[string]any{"content": "B-OUT"}})
	j.ev("tool.execution_complete", map[string]any{"toolCallId": "call_0", "success": true, "interactionId": "i1", "result": map[string]any{"content": "LATE-A-OUT"}})
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	untagged := &fxJournal{n: j.n}
	for _, l := range j.lines[:len(j.lines)-3] {
		untagged.lines = append(untagged.lines, strings.ReplaceAll(l, fxSession, fxOther))
	}
	untagged.ev("tool.execution_start", map[string]any{"toolCallId": "call_0", "toolName": "bash", "arguments": map[string]any{"command": "B-CMD"}})
	untagged.ev("tool.execution_complete", map[string]any{"toolCallId": "call_0", "success": true, "result": map[string]any{"content": "B-OUT"}})
	fxWrite(t, home, fxOther, untagged, map[string]any{"id": fxOther, "cwd": cwd})
	other2, err := fxRead(t, fxOther)
	if err != nil || len(other2) != 2 {
		t.Fatalf("untagged: segments %d (%v)", len(other2), err)
	}
	for i, want := range []string{"", "B-OUT"} {
		tools := fxNamed(fxSpans(other2[i]), "execute_tool")
		if len(tools) != 1 || fxStr(tools[0].GetAttributes(), "gen_ai.tool.call.result") != want {
			t.Errorf("untagged completion: turn %d tools %v, want result %q", i+1, tools, want)
		}
	}
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 2 {
		t.Fatalf("segments %d (%v)", len(segs), err)
	}
	a, b := fxNamed(fxSpans(segs[0]), "execute_tool"), fxNamed(fxSpans(segs[1]), "execute_tool")
	if len(a) != 1 || fxStr(a[0].GetAttributes(), "gen_ai.tool.call.result") != "LATE-A-OUT" || fxStr(a[0].GetAttributes(), "github.copilot.tool.parameters.command") != "A-CMD" {
		t.Errorf("turn one tool = %v, want only A's command and its own late result", a)
	}
	if len(b) != 1 || fxStr(b[0].GetAttributes(), "gen_ai.tool.call.result") != "B-OUT" || fxStr(b[0].GetAttributes(), "github.copilot.tool.parameters.command") != "B-CMD" {
		t.Errorf("turn two tool = %v", b)
	}
}

func TestCopilotHistoryStartWithoutRequestStaysOnTheOpenTurn(t *testing.T) {
	home := fxHome(t)
	cwd, other := t.TempDir(), t.TempDir()
	j := fxBasic(cwd)
	j.reply("i1", "p1", "c-a", "", []map[string]any{{"toolCallId": "call_0", "name": "bash", "arguments": map[string]any{"command": "A-CMD"}}})
	j.git(other, "beta/other", "github.com").user("i2", "p2", "TWO").turn("i2")
	j.tool("call_0", "bash", map[string]any{"command": "B-CMD"}, map[string]any{"success": true, "result": map[string]any{"content": "B-OUT"}})
	j.reply("i1", "p1", "c-late", "", []map[string]any{{"toolCallId": "call_9", "name": "read_agent", "arguments": map[string]any{"agent_id": "x"}}})
	j.tool("call_9", "read_agent", map[string]any{"agent_id": "x"}, map[string]any{"success": true})
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 2 {
		t.Fatalf("segments %d (%v)", len(segs), err)
	}
	for i, want := range [][]string{{"A-CMD", ""}, {"B-CMD"}} {
		var got []string
		for _, sp := range fxNamed(fxSpans(segs[i]), "execute_tool") {
			got = append(got, fxStr(sp.GetAttributes(), "github.copilot.tool.parameters.command"))
		}
		if !slices.Equal(got, want) {
			t.Errorf("turn %d tool commands = %q, want %q (the follow-up read_agent stays on turn one)", i+1, got, want)
		}
	}
}

func TestCopilotHistorySubagentsStayOnTheLaunchingTurn(t *testing.T) {
	home := fxHome(t)
	cwd, other := t.TempDir(), t.TempDir()
	j := fxBasic(cwd)
	j.turn("i1").usage(fxSession, 2, "launch", "agent", 1, 1).reply("i1", "p1", "launch", "", []map[string]any{{"toolCallId": "task-bg", "name": "task", "arguments": map[string]any{"mode": "background"}}})
	j.tool("task-bg", "task", map[string]any{"mode": "background"}, map[string]any{"success": true, "result": map[string]any{"content": "started"}})
	j.ev("subagent.started", map[string]any{"toolCallId": "task-bg", "agentName": "explore", "agentType": "explore"}, fxAgent("agent-bg"))
	j.ev("session.context_changed", map[string]any{"cwd": other, "pendingGitContext": true})
	j.ev("session.context_changed", map[string]any{"cwd": other})
	j.user("i2", "p2", "TURN-TWO").turn("i2").usage(fxSession, 3, "t2", "user", 1, 1).reply("i2", "p2", "t2", "", nil)
	j.ev("assistant.turn_start", map[string]any{"turnId": "0", "interactionId": "i1", "parentToolCallId": "task-bg"}, fxAgent("agent-bg"))
	j.usage("ephemeral-sub", 1, "sub-1", "sub-agent", 7, 1, fxAgent("agent-bg")).reply("i1", "", "sub-1", "", []map[string]any{{"toolCallId": "task-nested", "name": "task"}}, fxAgent("agent-bg"))
	j.tool("task-nested", "task", map[string]any{"mode": "sync"}, nil, fxAgent("agent-bg"))
	j.ev("subagent.started", map[string]any{"toolCallId": "task-nested", "agentName": "general-purpose"}, fxAgent("agent-nested"))
	j.usage("ephemeral-nested", 1, "nested-1", "sub-agent", 3, 1, fxAgent("agent-nested")).tool("nested-bash", "bash", map[string]any{"command": "ls"}, map[string]any{"success": true}, fxAgent("agent-nested"))
	j.ev("subagent.completed", map[string]any{"toolCallId": "task-nested", "durationMs": 500}, fxAgent("agent-nested"))
	j.ev("tool.execution_complete", map[string]any{"toolCallId": "task-nested", "success": true}, fxAgent("agent-bg"))
	j.ev("subagent.failed", map[string]any{"toolCallId": "task-bg", "durationMs": 9000, "error": "x"}, fxAgent("agent-bg"))
	j.usage(fxSession, 4, "follow", "agent", 2, 2).reply("i1", "p1", "follow", "BACKGROUND-DONE", nil)
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 2 {
		t.Fatalf("segments %d (%v)", len(segs), err)
	}
	if segs[0].Cwd != cwd || segs[1].Cwd != other || !segs[1].ExpectedOutsideGit || segs[0].ExpectedOutsideGit {
		t.Errorf("routing: %q %v / %q %v", segs[0].Cwd, segs[0].ExpectedOutsideGit, segs[1].Cwd, segs[1].ExpectedOutsideGit)
	}
	one, two := fxSpans(segs[0]), fxSpans(segs[1])
	if len(two) != 2 {
		t.Errorf("turn two carried %d spans, want its invoke and one chat", len(two))
	}
	trace := one[0].GetTraceId()
	byID := map[string]*tracepb.Span{}
	for _, sp := range one {
		if !bytes.Equal(sp.GetTraceId(), trace) {
			t.Errorf("%s left turn one's trace", sp.GetName())
		}
		byID[string(sp.GetSpanId())] = sp
	}
	nested := fxToolSpan(t, one, "nested-bash")
	chain := []string{}
	for sp := nested; sp != nil; sp = byID[string(sp.GetParentSpanId())] {
		chain = append(chain, sp.GetName())
	}
	want := []string{"execute_tool bash", "invoke_agent general-purpose", "execute_tool task", "invoke_agent explore", "execute_tool task", "invoke_agent"}
	if !slices.Equal(chain, want) {
		t.Errorf("nested ancestry %q, want %q", chain, want)
	}
	if bg := fxNamed(one, "invoke_agent explore"); len(bg) != 1 || bg[0].GetStatus().GetCode() != tracepb.Status_STATUS_CODE_ERROR {
		t.Error("failed background subagent not marked")
	}
	var subChats int
	for _, c := range fxNamed(one, "chat") {
		if fxStr(c.GetAttributes(), "github.copilot.initiator") == "sub-agent" {
			subChats++
			if _, ok := fxAttr(c.GetAttributes(), "github.copilot.interaction_id"); ok {
				t.Error("subagent chat carries an interaction id")
			}
		}
	}
	if subChats != 2 || len(fxNamed(one, "chat")) != 5 {
		t.Errorf("turn one chats %d, subagent chats %d", len(fxNamed(one, "chat")), subChats)
	}
}

func fxForkMsg(src, srcName, dst, dstName, before string) string {
	ref := func(id, name string) string {
		if name == "" {
			return id
		}
		return messagesQuote(name) + " (" + id + ")"
	}
	msg := "Forked from " + ref(src, srcName)
	if before != "" {
		msg += " before event " + before
	}
	return msg + " as " + ref(dst, dstName) + "."
}

func messagesQuote(s string) string {
	b := new(bytes.Buffer)
	b.WriteString(`"`)
	b.WriteString(strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s))
	b.WriteString(`"`)
	return b.String()
}

func TestCopilotHistoryForksUploadOnlyTheirOwnTurns(t *testing.T) {
	cwd := t.TempDir()
	parent := func(id string) *fxJournal {
		return (&fxJournal{}).start(id, cwd).git(cwd, "acme/app", "github.com").user("pi", "pp", "PARENT-TURN").turn("pi").usage(id, 1, "parent-call", "user", 9, 9).reply("pi", "pp", "parent-call", "", nil)
	}
	tricky := `odd " as "name\`
	for _, tc := range []struct {
		name    string
		build   func() *fxJournal
		ws      map[string]any
		spans   int
		title   bool
		wantErr error
	}{
		{"parent notice is not a fork", func() *fxJournal {
			return parent(fxSession).ev("session.info", map[string]any{"infoType": "fork", "message": "Forked this session into " + fxOther + "."})
		}, map[string]any{"name": "Kept"}, 2, true, nil},
		{"chained fork keeps only its own turn", func() *fxJournal {
			j := parent(fxSession).ev("session.info", map[string]any{"infoType": "fork", "message": fxForkMsg(fxThird, "", fxOther, "", "")})
			j.user("mid", "mp", "MIDDLE").turn("mid").usage(fxSession, 2, "mid-call", "user", 9, 9).reply("mid", "mp", "mid-call", "", nil)
			j.ev("session.info", map[string]any{"infoType": "fork", "message": fxForkMsg(fxOther, tricky, fxSession, tricky+" (fork)", "ev-7")})
			return j.user("own", "op", "OWN-TURN").turn("own").usage(fxSession, 3, "parent-call", "user", 77, 1).reply("own", "op", "parent-call", "", nil)
		}, map[string]any{"name": "Inherited"}, 2, false, nil},
		{"fork with nothing new", func() *fxJournal {
			return parent(fxSession).ev("session.info", map[string]any{"infoType": "fork", "message": fxForkMsg(fxOther, "", fxSession, "", "")})
		}, map[string]any{"name": "Inherited"}, 0, false, nil},
		{"fork notice for another session", func() *fxJournal {
			return parent(fxSession).ev("session.info", map[string]any{"infoType": "fork", "message": fxForkMsg(fxOther, "", fxThird, "", "")})
		}, nil, 0, false, errUnverifiedLineage},
		{"garbled fork notice", func() *fxJournal {
			return parent(fxSession).ev("session.info", map[string]any{"infoType": "fork", "message": "Forked from \"broken as " + fxSession + "."})
		}, nil, 0, false, errUnverifiedLineage},
		{"copied journal without a notice", func() *fxJournal { return parent(fxOther) }, nil, 0, false, errUnverifiedLineage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := fxHome(t)
			ws := map[string]any{"id": fxSession, "cwd": cwd}
			for k, v := range tc.ws {
				ws[k] = v
			}
			fxWrite(t, home, fxSession, tc.build(), ws)
			segs, err := fxRead(t, fxSession)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			spans, logs := fxAll(segs)
			if len(spans) != tc.spans || (len(fxEvents(logs, "terma.session.title")) == 1) != tc.title {
				t.Errorf("spans %d, titles %d", len(spans), len(fxEvents(logs, "terma.session.title")))
			}
			for _, sp := range fxNamed(spans, "chat") {
				if in, ok := fxAttr(sp.GetAttributes(), "gen_ai.usage.input_tokens"); !tc.title && (!ok || in.GetIntValue() != 77) {
					t.Errorf("fork's own call lost its receipt: %v", in)
				}
				if !tc.title && strings.Contains(fxStr(sp.GetAttributes(), "gen_ai.input.messages"), "PARENT") || strings.Contains(fxStr(sp.GetAttributes(), "gen_ai.input.messages"), "MIDDLE") {
					t.Error("a pre-fork turn was uploaded")
				}
			}
		})
	}
	if src, dst, ok := parseForkNotice(fxForkMsg(fxOther, tricky, fxSession, "", "ev-1")); !ok || src != fxOther || dst != fxSession {
		t.Errorf("parseForkNotice = %q %q %v", src, dst, ok)
	}
}

func TestCopilotHistoryTitleNeedsOneFolderAndTheWorkspaceName(t *testing.T) {
	cwd, other := t.TempDir(), t.TempDir()
	for _, tc := range []struct {
		name  string
		ws    map[string]any
		extra func(*fxJournal)
		want  bool
	}{
		{"named single folder", map[string]any{"name": "My session", "updated_at": fxBase.Add(5 * time.Hour).Format(time.RFC3339Nano)}, nil, true},
		{"summary is not a title", map[string]any{"summary": "Only a summary"}, nil, false},
		{"second folder", map[string]any{"name": "My session"}, func(j *fxJournal) {
			j.ev("session.context_changed", map[string]any{"cwd": other, "gitRoot": other, "repository": "acme/other", "repositoryHost": "github.com"})
		}, false},
		{"workspace in another folder", map[string]any{"name": "My session", "cwd": other}, nil, false},
		{"a scratch folder that became a repository", map[string]any{"name": "My session"}, func(j *fxJournal) {
			j.ev("session.resume", map[string]any{"context": map[string]any{"cwd": cwd}})
		}, false},
		{"another repository at the same folder", map[string]any{"name": "My session"}, func(j *fxJournal) {
			j.ev("session.resume", map[string]any{"context": map[string]any{"cwd": cwd, "gitRoot": cwd, "repository": "beta/other", "repositoryHost": "github.com"}})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := fxHome(t)
			j := fxBasic(cwd)
			if tc.extra != nil {
				tc.extra(j)
			}
			ws := map[string]any{"id": fxSession, "cwd": cwd}
			for k, v := range tc.ws {
				ws[k] = v
			}
			fxWrite(t, home, fxSession, j, ws)
			segs, err := fxRead(t, fxSession)
			if err != nil {
				t.Fatal(err)
			}
			spans, logs := fxAll(segs)
			titles := fxEvents(logs, "terma.session.title")
			if (len(titles) == 1) != tc.want {
				t.Fatalf("titles = %d", len(titles))
			}
			if !tc.want {
				return
			}
			var last uint64
			for _, sp := range spans {
				last = max(last, sp.GetEndTimeUnixNano())
			}
			at := titles[0].GetTimeUnixNano()
			if at <= last || at != uint64(fxBase.Add(5*time.Hour).UnixNano()) || fxStr(titles[0].GetAttributes(), "terma.session.title") != "My session" {
				t.Errorf("title at %d (last span end %d): %v", at, last, titles[0].GetAttributes())
			}
		})
	}
}

func TestCopilotHistoryNoTitleWhenAScratchFolderBecameARepository(t *testing.T) {
	home := fxHome(t)
	scratch := t.TempDir()
	j := (&fxJournal{}).start(fxSession, scratch).ev("session.context_changed", map[string]any{"cwd": scratch})
	j.user("i1", "p1", "SCRATCH").turn("i1").usage(fxSession, 1, "c1", "user", 1, 1).reply("i1", "p1", "c1", "", nil)
	j.ev("session.resume", map[string]any{"context": map[string]any{"cwd": scratch, "gitRoot": scratch, "branch": "main"}})
	j.user("i2", "p2", "GITLAB").turn("i2").usage(fxSession, 2, "c2", "user", 1, 1).reply("i2", "p2", "c2", "", nil)
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": scratch, "name": "Private scratch name"})
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 2 || !segs[0].ExpectedOutsideGit || segs[1].ExpectedOutsideGit {
		t.Fatalf("segments %+v (%v)", segs, err)
	}
	if _, logs := fxAll(segs); len(fxEvents(logs, "terma.session.title")) != 0 {
		t.Error("a title named in a scratch folder went out with the repository turn")
	}
}

func TestCopilotHistoryGitContextSettlement(t *testing.T) {
	home := fxHome(t)
	cwd, scratch := t.TempDir(), t.TempDir()
	j := (&fxJournal{}).start(fxSession, cwd).user("i1", "p1", "EARLY").turn("i1").usage(fxSession, 1, "c1", "user", 1, 1).reply("i1", "p1", "c1", "", nil)
	j.git(cwd, "acme/app", "ghe.example.com")
	j.ev("session.context_changed", map[string]any{"cwd": scratch, "pendingGitContext": true})
	j.user("i2", "p2", "SCRATCH").turn("i2")
	j.ev("session.context_changed", map[string]any{"cwd": scratch, "branch": ""})
	j.ev("session.context_changed", map[string]any{"cwd": cwd, "pendingGitContext": true}).user("i3", "p3", "LEGACY").turn("i3")
	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd, "repository": "acme/app", "host_type": "github", "branch": "ws-branch"})
	segs, err := fxRead(t, fxSession)
	if err != nil || len(segs) != 3 {
		t.Fatalf("segments %d (%v)", len(segs), err)
	}
	if segs[0].FallbackRepoURL != "https://ghe.example.com/acme/app" || segs[0].UnverifiedRepo || segs[0].FallbackBranch != "main" {
		t.Errorf("pending turn not backfilled: %+v", segs[0])
	}
	if segs[1].Cwd != scratch || !segs[1].ExpectedOutsideGit || segs[1].FallbackRepoURL != "" || segs[1].FallbackBranch != "" {
		t.Errorf("scratch turn: %+v", segs[1])
	}
	if segs[2].Cwd != cwd || segs[2].FallbackRepoURL != "" || !segs[2].UnverifiedRepo || segs[2].ExpectedOutsideGit || segs[2].FallbackBranch != "" {
		t.Errorf("a turn whose Git context never settled is not held back from routing: %+v", segs[2])
	}
}

func TestCopilotFallbackRepo(t *testing.T) {
	for _, tc := range []struct {
		repo, hostType, host, url string
		unverified                bool
	}{
		{"", "", "", "", false},
		{"acme/app", "github", "github.com", "https://github.com/acme/app", false},
		{"acme/app", "github", "ghe.example.com", "https://ghe.example.com/acme/app", false},
		{"org/proj/repo", "ado", "dev.azure.com", "https://dev.azure.com/org/proj/_git/repo", false},
		{"org/proj/repo", "ado", "ssh.dev.azure.com", "https://ssh.dev.azure.com/v3/org/proj/repo", false},
		{"https://github.com/acme/app.git", "", "", "https://github.com/acme/app", false},
		{"https://localhost/x", "", "", "", true},
		{"acme/app", "github", "", "", true},
		{"acme", "github", "github.com", "", true},
		{"acme/../app", "github", "github.com", "", true},
		{"acme/app", "github", "evil.com/x", "", true},
		{"acme/app", "github", "user@github.com", "", true},
	} {
		url, unverified := copilotFallbackRepo(tc.repo, tc.hostType, tc.host)
		if url != tc.url || unverified != tc.unverified {
			t.Errorf("copilotFallbackRepo(%q, %q, %q) = %q, %v; want %q, %v", tc.repo, tc.hostType, tc.host, url, unverified, tc.url, tc.unverified)
		}
	}
}
