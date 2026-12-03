//go:build !windows

package opencode

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

func seedV1Tools(f *ocFixture, sid, repo string) {
	at := t0 + 1000
	f.v1Msg(sid, "u1", at, userMsg(at))
	f.v1Part(sid, "u1", "p1", at, obj{"type": "text", "text": "SECRET-PROMPT"})
	f.v1Part(sid, "u1", "p1b", at, obj{"type": "text", "text": "system note", "synthetic": true})
	f.v1Msg(sid, "a1", at+10, asstMsg("u1", repo, at+10, nil))
	f.v1Part(sid, "a1", "q0", at+10, obj{"type": "step-start"})
	f.v1Part(sid, "a1", "q1", at+11, obj{"type": "text", "text": "SECRET-REPLY"})
	f.v1Part(sid, "a1", "q2", at+12, obj{"type": "tool", "callID": "c-bash", "tool": "bash", "state": obj{"status": "completed", "input": obj{"command": "git commit"}, "output": "", "title": "run", "metadata": obj{"exit": 0}, "time": obj{"start": at + 12, "end": at + 13, "compacted": at + 99}}})
	f.v1Part(sid, "a1", "q3", at+14, obj{"type": "tool", "callID": "c-write", "tool": "write", "state": obj{"status": "completed", "input": obj{"filePath": "rel/app.go", "content": "SECRET-CONTENT"}, "output": "ok", "metadata": obj{}, "time": obj{"start": at + 14, "end": at + 15}}})
	f.v1Part(sid, "a1", "q4", at+16, obj{"type": "tool", "callID": "c-patch", "tool": "apply_patch", "state": obj{"status": "completed", "input": obj{}, "output": "done", "metadata": obj{"files": []obj{{"filePath": filepath.Join(repo, "a.go")}, {"filePath": "~/outside.txt", "movePath": "sublink/../secret.txt"}}}, "time": obj{"start": at + 16, "end": at + 17}}})
	f.v1Part(sid, "a1", "q5", at+18, obj{"type": "tool", "callID": "c-rule", "tool": "bash", "state": obj{"status": "error", "input": obj{"command": "rm"}, "error": ruleRefusal + " you from using this", "time": obj{"start": at + 18, "end": at + 19}}})
	f.v1Part(sid, "a1", "q6", at+20, obj{"type": "tool", "callID": "c-ask", "tool": "bash", "state": obj{"status": "error", "input": obj{"command": "rm"}, "error": askRefusal + " to use this specific tool call.", "time": obj{"start": at + 20, "end": at + 21}}})
	f.v1Part(sid, "a1", "q7", at+22, obj{"type": "tool", "callID": "", "tool": "task", "state": obj{"status": "completed", "input": nil, "output": "sub done", "metadata": obj{"sessionId": "ses_child"}, "time": obj{"start": at + 22, "end": at + 23}}})
	f.v1Part(sid, "a1", "q8", at+24, obj{"type": "tool", "callID": "c-run", "tool": "bash", "state": obj{"status": "running", "input": obj{}}})
	f.v1Msg(sid, "u2", at+100, userMsg(at+100))
	f.v1Part(sid, "u2", "r1", at+100, obj{"type": "text", "text": "/review expanded", "synthetic": true})
	f.v1Msg(sid, "a2", at+110, asstMsg("u2", repo, at+110, obj{"time": obj{"created": at + 110}, "cost": 0, "tokens": obj{"input": 0, "output": 0}}))
	f.v1Part(sid, "a2", "s1", at+111, obj{"type": "tool", "callID": "c-late", "tool": "read", "state": obj{"status": "completed", "input": obj{"filePath": "x.go"}, "output": "x", "time": obj{"start": at + 111, "end": at + 112}}})
	f.v1Msg(sid, "u3", at+200, userMsg(at+200))
	f.v1Part(sid, "u3", "t1", at+200, obj{"type": "compaction", "auto": true})
	f.v1Msg(sid, "a3", at+210, asstMsg("u3", repo, at+210, obj{"summary": true}))
	f.v1Part(sid, "a3", "t2", at+211, obj{"type": "text", "text": "SUMMARY"})
	f.v1Msg(sid, "a4", at+300, asstMsg("u3", repo, at+300, obj{"summary": true, "time": obj{"created": at + 300}}))
	f.v1Msg(sid, "a5", at+400, asstMsg("u2", repo, at+400, obj{"error": obj{"name": "APIError", "data": obj{"message": "bad gateway"}}, "time": obj{"created": at + 400}, "cost": 0, "tokens": obj{"input": 0, "output": 7}}))
}

func TestOpenCodeV1SessionEncodesTheLiveWire(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1)
	f.v1Session("ses_a", "", repo, "Fix the build", t0)
	seedV1Tools(f, "ses_a", repo)
	f.close()

	c := mustRead(t, f.path, "ses_a", nil)
	if got := c.cwds(); !slices.Equal(got, []string{repo}) {
		t.Fatalf("cwds = %v", got)
	}
	prompts := c.events(promptEvent)
	if len(prompts) != 2 || prompts[0].Body.GetStringValue() != "SECRET-PROMPT" || prompts[1].Body.GetStringValue() != "" {
		t.Fatalf("prompts = %v", prompts)
	}
	if v, ok := attr(prompts[1].Attributes, "opencode.prompt.length"); !ok || v.GetIntValue() != 0 {
		t.Errorf("/review prompt length = %v, %v", v, ok)
	}
	chat := c.span("chat m")
	if chat == nil || attrStr(chat.Attributes, "opencode.parent_message.id") != "u1" || attrStr(chat.Attributes, "gen_ai.completion") != "SECRET-REPLY" {
		t.Fatalf("chat span = %v", chat)
	}
	bash := c.toolSpan("a1:c-bash")
	if v, ok := attr(bash.Attributes, "opencode.tool.exit_code"); !ok || v.GetIntValue() != 0 {
		t.Errorf("exit_code 0 must be present: %v %v", v, ok)
	}
	if v, ok := attr(bash.Attributes, "opencode.tool.output_bytes"); !ok || v.GetIntValue() != 0 {
		t.Errorf("output_bytes 0 must be present: %v %v", v, ok)
	}
	for id, want := range map[string][2]string{"a1:c-rule": {"denied", "rule"}, "a1:c-ask": {"denied", "ask"}} {
		s := c.toolSpan(id)
		if attrStr(s.Attributes, "opencode.tool.status") != want[0] || attrStr(s.Attributes, "opencode.tool.denial") != want[1] {
			t.Errorf("%s: %s/%s", id, attrStr(s.Attributes, "opencode.tool.status"), attrStr(s.Attributes, "opencode.tool.denial"))
		}
	}
	task := c.toolSpan("a1:q7")
	if task == nil || attrStr(task.Attributes, "opencode.tool.subagent_session.id") != "ses_child" {
		t.Errorf("task with no call id falls back to the part id and names its subagent: %v", task)
	}
	if _, ok := attr(task.Attributes, "gen_ai.tool.call.arguments"); ok {
		t.Errorf("null input must leave arguments out")
	}
	if c.toolSpan("a1:c-run") != nil {
		t.Errorf("a running tool went out")
	}
	if c.toolSpan("a2:c-late") == nil {
		t.Errorf("a finished tool under an unfinished reply must still go out")
	}
	if got := attrStrs(c.toolSpan("a1:c-write").Attributes, "opencode.tool.files"); !slices.Equal(got, []string{filepath.Join(repo, "rel/app.go")}) {
		t.Errorf("write files = %v", got)
	}
	var touched [][]string
	for _, l := range c.touched {
		touched = append(touched, attrStrs(l.Attributes, "terma.files.paths"))
	}
	want := [][]string{{"rel/app.go"}, {filepath.Join(repo, "a.go"), "~/outside.txt", "sublink/../secret.txt"}}
	if !slices.EqualFunc(touched, want, slices.Equal) {
		t.Errorf("touched = %v, want raw paths %v", touched, want)
	}
	var compactions []string
	for _, s := range c.spans {
		if attrStr(s.Attributes, "opencode.call.kind") == "compaction" {
			compactions = append(compactions, attrStr(s.Attributes, "opencode.call.id")+"/"+attrStr(s.Attributes, "opencode.compaction.reason"))
			if _, ok := attr(s.Attributes, "opencode.parent_message.id"); ok {
				t.Errorf("compaction carries a parent message")
			}
		}
	}
	if !slices.Equal(compactions, []string{"a3/auto"}) {
		t.Errorf("compactions = %v", compactions)
	}
	failed := c.span("chat m")
	for _, s := range c.spans {
		if attrStr(s.Attributes, "opencode.call.id") == "a5" {
			failed = s
		}
	}
	if attrStr(failed.Attributes, "error.type") != "APIError" || attrStr(failed.Attributes, "opencode.error.message") != "bad gateway" {
		t.Errorf("failed call = %v", failed.Attributes)
	}
	if _, ok := attr(failed.Attributes, "gen_ai.usage.input_tokens"); ok {
		t.Errorf("a failed call keeps a zero token count")
	}
	titles := c.events(titleEvent)
	if len(titles) != 1 || titles[0].Body.GetStringValue() != "Fix the build" {
		t.Fatalf("titles = %v", titles)
	}
	first := uint64(1 << 63)
	for _, s := range c.spans {
		first = min(first, s.StartTimeUnixNano)
	}
	for _, l := range c.logs {
		first = min(first, l.TimeUnixNano)
	}
	if titles[0].TimeUnixNano != first {
		t.Errorf("title at %d, first event at %d", titles[0].TimeUnixNano, first)
	}
	for _, s := range c.spans {
		if len(s.TraceId) != 16 || len(s.SpanId) != 8 || s.StartTimeUnixNano == 0 || s.EndTimeUnixNano < s.StartTimeUnixNano {
			t.Errorf("span %s ids/times: %x %x %d %d", s.Name, s.TraceId, s.SpanId, s.StartTimeUnixNano, s.EndTimeUnixNano)
		}
	}
	all := ""
	for _, s := range c.segs {
		all += s.NativeTraces.String() + s.NativeLogs.String()
	}
	if strings.Contains(all, "NEVER-READ-THIS") {
		t.Fatal("the account table was read")
	}
}

func TestOpenCodeV1MovedSessionRoutesEachTurnAndDropsTheTitle(t *testing.T) {
	dataDir := isolate(t)
	repoA, repoB := t.TempDir(), t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1)
	f.v1Session("ses_m", "", repoA, "Moved", t0)
	at := t0 + 1000
	f.v1Msg("ses_m", "u1", at, userMsg(at))
	f.v1Part("ses_m", "u1", "p1", at, obj{"type": "text", "text": "PROMPT-A"})
	f.v1Msg("ses_m", "a1", at+1, asstMsg("u1", repoA, at+1, nil))
	f.v1Msg("ses_m", "u2", at+10, userMsg(at+10))
	f.v1Part("ses_m", "u2", "p2", at+10, obj{"type": "text", "text": "PROMPT-B"})
	f.v1Msg("ses_m", "a2", at+11, asstMsg("u2", repoB, at+11, nil))
	f.v1Msg("ses_m", "u3", at+20, userMsg(at+20))
	f.v1Part("ses_m", "u3", "p3", at+20, obj{"type": "text", "text": "ORPHAN"})
	f.v1Msg("ses_m", "a3", at+30, asstMsg("u2", "", at+30, nil))
	f.close()

	c := mustRead(t, f.path, "ses_m", nil)
	byCwd := map[string][]string{}
	for _, seg := range c.segs {
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			for _, l := range rl.ScopeLogs[0].LogRecords {
				byCwd[seg.Cwd] = append(byCwd[seg.Cwd], l.Body.GetStringValue())
			}
		}
	}
	if !slices.Equal(byCwd[repoA], []string{"PROMPT-A"}) || !slices.Equal(byCwd[repoB], []string{"PROMPT-B"}) || len(byCwd) != 2 {
		t.Errorf("prompts by cwd = %v", byCwd)
	}
	if len(c.spans) != 2 {
		t.Errorf("a reply with no cwd must stay home: %d spans", len(c.spans))
	}

	alias := filepath.Join(t.TempDir(), "alias")
	if err := osSymlink(repoA, alias); err != nil {
		t.Fatal(err)
	}
	g := newFixture(t, filepath.Join(dataDir, "opencode-alias.db"), ddlV1)
	g.v1Session("ses_alias", "", repoA, "Aliased", t0)
	g.v1Msg("ses_alias", "u1", at, userMsg(at))
	g.v1Part("ses_alias", "u1", "p1", at, obj{"type": "text", "text": "hi"})
	g.v1Msg("ses_alias", "a1", at+1, asstMsg("u1", alias, at+1, nil))
	g.v1Msg("ses_alias", "a2", at+2, asstMsg("u1", "", at+2, nil))
	g.close()
	c = mustRead(t, g.path, "ses_alias", nil)
	if got := c.cwds(); !slices.Equal(got, []string{alias}) || len(c.events(titleEvent)) != 1 || len(c.spans) != 2 {
		t.Errorf("a symlinked alias of the session folder is one cwd: cwds %v, titles %d, spans %d", got, len(c.events(titleEvent)), len(c.spans))
	}
}

func TestOpenCodeForksUploadOnlyTheirOwnTurns(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1, ddlV2a, ddlV2bExtra)
	f.v1Session("ses_f1", "", repo, "Copied title", t0+5000)
	f.v1Msg("ses_f1", "u0", t0+1000, userMsg(t0+1000))
	f.v1Part("ses_f1", "u0", "p0", t0+1000, obj{"type": "text", "text": "PARENT-TURN"})
	f.v1Msg("ses_f1", "u1", t0+6000, userMsg(t0+6000))
	f.v1Part("ses_f1", "u1", "p1", t0+6000, obj{"type": "text", "text": "FORK-TURN"})
	f.v1Session("ses_empty", "", repo, "Copied title", t0+5000)
	f.v1Msg("ses_empty", "eu0", t0+1000, userMsg(t0+1000))
	f.v1Part("ses_empty", "eu0", "e0", t0+1000, obj{"type": "text", "text": "PARENT-TURN"})

	f.v2Session("ses_f2", "", repo, "Copied title", t0, obj{"fork_session_id": "ses_src", "fork_boundary": `{"type":"through","messageID":"msg_b"}`})
	f.v2Msg("ses_f2", "msg_a", "user", 1, t0+10, obj{"text": "PARENT-1"})
	f.v2Msg("ses_f2", "msg_b", "user", 2, t0+20, obj{"text": "PARENT-2"})
	f.v2Msg("ses_f2", "msg_fork_notice_ses_f2", "synthetic", 3, t0+30, obj{"text": "forked"})
	f.v2Msg("ses_f2", "msg_c", "user", 4, t0+40, obj{"text": "FORK-2"})
	f.close()

	for id, want := range map[string][]string{"ses_f1": {"FORK-TURN"}, "ses_f2": {"FORK-2"}, "ses_empty": nil} {
		c := mustRead(t, f.path, id, nil)
		var got []string
		for _, l := range c.events(promptEvent) {
			got = append(got, l.Body.GetStringValue())
		}
		if !slices.Equal(got, want) || len(c.events(titleEvent)) != 0 {
			t.Errorf("%s: prompts %v, titles %d", id, got, len(c.events(titleEvent)))
		}
	}
}

func TestOpenCodeV2SessionsReadPartsMovesAndCompactions(t *testing.T) {
	dataDir := isolate(t)
	repoA, repoB := t.TempDir(), t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV2a, ddlV2bExtra)
	f.v2Session("ses_v", "", repoB, "Moved v2", t0, nil)
	f.v2Msg("ses_v", "msg_u1", "user", 1, t0+10, obj{"text": "PRE-MOVE", "time": obj{"created": t0 + 10}})
	f.v2Msg("ses_v", "msg_a1", "assistant", 2, t0+20, obj{"agent": "build", "model": obj{"id": "m2", "providerID": "fake"}, "content": []obj{}, "finish": "stop", "cost": 0.1, "tokens": obj{"input": 1, "output": 1, "reasoning": 0, "cache": obj{"read": 0, "write": 0}}, "time": obj{"created": t0 + 20, "completed": t0 + 25}})
	f.v2Part("ses_v", "msg_a1", 0, "text", "", t0+21, obj{"type": "text", "text": "REPLY-A"})
	f.v2Part("ses_v", "msg_a1", 1, "tool", "call_p", t0+22, obj{"type": "tool", "id": "call_p", "name": "patch", "state": obj{"status": "completed", "input": obj{"patch": "x"}, "content": []obj{{"type": "text", "text": "patched"}}, "metadata": obj{"files": []obj{{"file": filepath.Join(repoA, "p.go"), "patch": "Index: idx.go\r\n"}}, "exit": 0}}, "time": obj{"created": t0 + 22, "completed": t0 + 23}})
	f.v2Part("ses_v", "msg_a1", 2, "tool", "call_d", t0+23, obj{"type": "tool", "id": "call_d", "name": "shell", "state": obj{"status": "error", "input": obj{}, "error": obj{"type": "permission.rejected", "message": "Permission denied: shell"}}, "time": obj{"created": t0 + 23}})
	f.v2Part("ses_v", "msg_a1", 3, "tool", "call_s", t0+24, obj{"type": "tool", "id": "call_s", "name": "subagent", "state": obj{"status": "completed", "input": obj{}, "content": []obj{}, "metadata": obj{"sessionID": "ses_kid"}}, "time": obj{"created": t0 + 24}})
	f.v2Msg("ses_v", "msg_mv", "location-switched", 3, t0+30, obj{"location": obj{"directory": repoB}, "previous": obj{"location": obj{"directory": repoA}}})
	f.v2Msg("ses_v", "msg_a2", "assistant", 4, t0+40, obj{"agent": "build", "model": obj{"id": "m2", "providerID": "fake"}, "content": []obj{{"type": "text", "text": "REPLY-B"}}, "finish": "stop", "time": obj{"created": t0 + 40, "completed": t0 + 41}})
	f.v2Msg("ses_v", "msg_c1", "compaction", 5, t0+50, obj{"status": "running", "reason": "auto", "summary": ""})
	f.v2Msg("ses_v", "msg_c2", "compaction", 6, t0+60, obj{"status": "completed", "reason": "manual", "summary": "SUMMARY-2", "model": obj{"id": "m2", "providerID": "fake"}, "cost": 0.2, "tokens": obj{"input": 5, "output": 1, "reasoning": 0, "cache": obj{"read": 0, "write": 0}}, "time": obj{"created": t0 + 60}})
	f.v2Msg("ses_v", "msg_x", "system", 7, t0+70, obj{"text": "SYSTEM"})
	f.close()

	c := mustRead(t, f.path, "ses_v", nil)
	if got := c.cwds(); !slices.Equal(got, []string{repoA, repoB}) {
		t.Fatalf("cwds = %v", got)
	}
	a2 := c.span("chat m2")
	for _, s := range c.spans {
		if attrStr(s.Attributes, "opencode.call.id") == "msg_a2" {
			a2 = s
		}
	}
	if _, ok := attr(a2.Attributes, "opencode.parent_message.id"); ok {
		t.Errorf("a reply after a move must not point at the prompt before it")
	}
	if p := c.toolSpan("msg_a1:call_p"); attrStr(p.Attributes, "gen_ai.tool.call.result") != "patched" {
		t.Errorf("patch result = %v", p.Attributes)
	}
	if d := c.toolSpan("msg_a1:call_d"); attrStr(d.Attributes, "opencode.tool.status") != "denied" || attrStr(d.Attributes, "opencode.tool.denial") != "rule" {
		t.Errorf("denied = %v", d.Attributes)
	}
	if s := c.toolSpan("msg_a1:call_s"); attrStr(s.Attributes, "opencode.tool.subagent_session.id") != "ses_kid" {
		t.Errorf("subagent = %v", s.Attributes)
	}
	if len(c.touched) != 1 || !slices.Equal(attrStrs(c.touched[0].Attributes, "terma.files.paths"), []string{filepath.Join(repoA, "p.go"), "idx.go"}) {
		t.Errorf("touched = %v", c.touched)
	}
	var comps []string
	for _, s := range c.spans {
		if attrStr(s.Attributes, "opencode.call.kind") == "compaction" {
			comps = append(comps, attrStr(s.Attributes, "opencode.call.id")+"/"+attrStr(s.Attributes, "gen_ai.completion"))
		}
	}
	if !slices.Equal(comps, []string{"compaction:msg_c2/SUMMARY-2"}) {
		t.Errorf("compactions = %v", comps)
	}
	if len(c.events(titleEvent)) != 0 {
		t.Errorf("a moved session's title went out")
	}

	g := newFixture(t, filepath.Join(dataDir, "opencode-two.db"), ddlV2a)
	g.v2Session("ses_inline", "", repoA, "Inline", t0, nil)
	g.v2Msg("ses_inline", "msg_u", "user", 1, t0+10, obj{"text": "", "content": []obj{{"type": "text", "text": "MIGRATED-TEXT"}}})
	g.v2Msg("ses_inline", "msg_a", "assistant", 2, t0+20, obj{"agent": "build", "model": obj{"id": "m"}, "content": []obj{{"type": "text", "text": "INLINE"}, {"type": "tool", "callID": "c1", "tool": "edit", "state": obj{"status": "completed", "input": obj{"filePath": "e.go"}, "output": "edited"}}}, "time": obj{"created": t0 + 20, "completed": t0 + 30}})
	g.close()
	c = mustRead(t, g.path, "ses_inline", nil)
	if p := c.events(promptEvent); len(p) != 1 || p[0].Body.GetStringValue() != "MIGRATED-TEXT" {
		t.Errorf("inline prompt = %v", p)
	}
	if e := c.toolSpan("msg_a:c1"); e == nil || attrStr(e.Attributes, "gen_ai.tool.call.result") != "edited" || len(c.touched) != 1 {
		t.Errorf("inline edit = %v, touched %d", e, len(c.touched))
	}
	if len(c.events(titleEvent)) != 1 {
		t.Errorf("a plain 2.x session keeps its title")
	}
}

func TestOpenCodeContentConsentFollowsSetupSelection(t *testing.T) {
	a := Agent{}
	if !a.ContentConsented(hookrun.Consent{Global: true}) || !a.ContentConsented(hookrun.Consent{Agents: []string{"opencode"}}) || a.ContentConsented(hookrun.Consent{Agents: []string{"claude"}}) {
		t.Fatal("consent")
	}
}

func TestOpenCodeParentLinkNeedsTheParentPresent(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1)
	f.v1Session("ses_kid", "ses_dad", repo, "Child title", t0)
	f.v1Msg("ses_kid", "u1", t0+10, userMsg(t0+10))
	f.v1Part("ses_kid", "u1", "p1", t0+10, obj{"type": "text", "text": "task prompt"})
	f.close()
	for _, present := range []bool{false, true} {
		c := mustRead(t, f.path, "ses_kid", func(string) bool { return present })
		got := attrStr(c.logs[0].Attributes, "opencode.parent_session.id")
		if (got == "ses_dad") != present || len(c.events(titleEvent)) != 0 {
			t.Errorf("present=%v: parent %q titles %d", present, got, len(c.events(titleEvent)))
		}
	}
	if c := mustRead(t, f.path, "ses_kid", nil); attrStr(c.logs[0].Attributes, "opencode.parent_session.id") != "" {
		t.Errorf("no ParentPresent must fail closed")
	}
}

func TestOpenCodeSanitizesAndTruncatesLikeTheLivePlugin(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1)
	f.v1Session("ses_u", "", repo, "bad\xff title", t0)
	f.exec(`UPDATE session SET title = CAST(? AS TEXT) WHERE id = 'ses_u'`, []byte("bad\xff title"))
	long := strings.Repeat("😀", maxText)
	f.v1Msg("ses_u", "u1", t0+10, userMsg(t0+10))
	f.v1Part("ses_u", "u1", "p1", t0+10, obj{"type": "text", "text": long})
	f.v1Msg("ses_u", "a1", t0+20, asstMsg("u1", repo, t0+20, nil))
	f.exec(`INSERT INTO part VALUES ('p2', 'a1', 'ses_u', ?, ?, CAST(? AS TEXT))`, t0+21, t0+22, append(append([]byte(`{"type":"tool","callID":"c1","tool":"bash","state":{"status":"completed","input":{"x":"`), 0xfe), []byte(`"},"output":"o"}}`)...))
	f.close()
	c := mustRead(t, f.path, "ses_u", nil)
	p := c.events(promptEvent)[0]
	if v, _ := attr(p.Attributes, "opencode.prompt.length"); v.GetIntValue() != int64(2*maxText) {
		t.Errorf("utf-16 length = %d", v.GetIntValue())
	}
	if body := p.Body.GetStringValue(); !strings.HasSuffix(body, "…") || utf16Len(strings.TrimSuffix(body, "…")) != maxText {
		t.Errorf("truncated length = %d", utf16Len(body))
	}
	if ti := c.events(titleEvent); len(ti) != 1 || !strings.Contains(ti[0].Body.GetStringValue(), "�") {
		t.Errorf("title = %v", ti)
	}
}

func osSymlink(target, link string) error { return os.Symlink(target, link) }
