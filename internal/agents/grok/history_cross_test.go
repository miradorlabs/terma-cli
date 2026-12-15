package grok

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func (g *grokRig) segments(id string) []agents.HistorySegment {
	g.t.Helper()
	f, ok := g.discover()[id]
	if !ok {
		g.t.Fatalf("session %s not discovered", id)
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), f, agents.HistoryReadOptions{IncludeSupplemental: true}, func(s agents.HistorySegment) error {
		segs = append(segs, s)
		return nil
	}); err != nil {
		g.t.Fatal(err)
	}
	return segs
}

func TestGrokHistorySendsContentLikeTheOtherAgents(t *testing.T) {
	g := newGrokRig(t)
	other := filepath.Join(g.excluded, "file.txt")
	l := g.lines(sessA).user("PROMPT", 0).
		tool("call-r", "read_file", map[string]any{"target_file": other}, map[string]any{"type": "ReadFile", "FileContent": map[string]any{"content": "READ-OUTPUT"}}, "").
		tool("call-s", "run_terminal_command", map[string]any{"command": "cat " + other + " */*"}, map[string]any{"type": "Bash", "exit_code": 0, "output": "SHELL-OUTPUT"}, "").
		tool("call-g", "grep", map[string]any{"pattern": "x", "path": g.excluded}, map[string]any{"type": "GrepSearch", "file_matches": []any{map[string]any{"path": other}}}, "").
		reply("REPLY").done(prompt1, usage("m", 1, 1, 1))
	g.session(g.collected, sessA, nil, l.out...)
	recs := g.mustUpload(sessA)
	text := sentText(recs)
	for _, want := range []string{"PROMPT", "READ-OUTPUT", "SHELL-OUTPUT", "REPLY", "TITLE-" + sessA} {
		if !strings.Contains(text, want) {
			t.Errorf("%s did not leave", want)
		}
	}
	if got := named(recs, "grok_code.tool_result")[0].str("file_path"); got != other {
		t.Errorf("file_path = %q", got)
	}
	if n, _ := g.count(sessA); n != len(recs) {
		t.Errorf("planning counted %d, upload sent %d", n, len(recs))
	}
	for _, seg := range g.segments(sessA) {
		if seg.Cwd != g.collected || seg.FallbackRepoURL != g.remote(g.collected) || seg.FallbackBranch != "main" {
			t.Errorf("segment routes by %q %q %q", seg.Cwd, seg.FallbackRepoURL, seg.FallbackBranch)
		}
	}
}

func TestGrokHistoryLeavesRoutingToTheUploader(t *testing.T) {
	g := newGrokRig(t)
	gone := filepath.Join(g.excluded, "worktrees", "gone")
	g.session(gone, sessA, map[string]any{"git_remotes": []string{g.remote(g.collected)}}, g.lines(sessA).user("p", 0).done(prompt1, usage("m", 1, 1, 1)).out...)
	g.session(g.excluded, sessB, nil, g.lines(sessB).user("p", 0).done(prompt1, usage("m", 1, 1, 1)).out...)
	for id, cwd := range map[string]string{sessA: gone, sessB: g.excluded} {
		segs := g.segments(id)
		if len(segs) == 0 {
			t.Fatalf("%s sent nothing", id)
		}
		if segs[0].Cwd != cwd {
			t.Errorf("%s routes by %q, want %q", id, segs[0].Cwd, cwd)
		}
	}
	if got := g.segments(sessA)[0].FallbackRepoURL; got != g.remote(g.collected) {
		t.Errorf("a deleted worktree lost its recorded remote: %q", got)
	}
}

func TestGrokObservesWorktreeOriginBeforeReplay(t *testing.T) {
	g := newGrokRig(t)
	cwd := filepath.Join(g.home, "worktrees", "app", "gone")
	for _, remotes := range [][]string{{g.remote(g.excluded)}, {g.remote(g.collected), g.remote(g.excluded)}, {"/local"}, {}} {
		dir := g.session(cwd, sessA, map[string]any{"git_remotes": remotes}, "")
		if err := os.Remove(filepath.Join(dir, grokUpdatesName)); err != nil {
			t.Fatal(err)
		}
		want := ""
		if len(remotes) == 1 && remotes[0] == g.remote(g.excluded) {
			want = remotes[0]
		}
		observed := false
		opts := agents.HistoryDiscoverOptions{ObserveOrigin: func(path, remote string) {
			observed = path == cwd && remote == want
		}}
		if _, err := (Agent{}).DiscoverHistory(t.Context(), opts); err != nil || !observed {
			t.Fatalf("remotes %v: observed=%t, err=%v", remotes, observed, err)
		}
	}
}

func TestGrokHistorySubagents(t *testing.T) {
	g := newGrokRig(t)
	spawn := func(child string) map[string]any {
		return map[string]any{"type": "Text", "text": "Subagent started in background.\nsubagent_id: " + child + "\nmore"}
	}
	parent := g.lines(sessA).user("PARENT-PROMPT", 0).
		tool("call-s", toolSpawnSubagent, map[string]any{"prompt": "EXCERPT"}, spawn(sessB), "").
		add(map[string]any{"sessionUpdate": "subagent_spawned", "child_session_id": sessB, "subagent_type": "general-purpose"}).
		tool("call-t", toolSpawnSubagent, map[string]any{"prompt": "go"}, spawn(sessC), "").
		add(map[string]any{"sessionUpdate": "subagent_spawned", "child_session_id": sessC}).
		done(prompt1, usage("grok-4.7-build", 3, 1, 1)).
		add(map[string]any{"sessionUpdate": "subagent_finished", "child_session_id": sessB, "status": "cancelled", "duration_ms": 30}).
		add(map[string]any{"sessionUpdate": "subagent_finished", "child_session_id": sessE, "status": "completed"})
	pdir := g.session(g.collected, sessA, nil, parent.out...)
	g.meta(pdir, sessA, sessB, map[string]any{"subagent_type": "reviewer"})
	g.meta(pdir, sessA, sessC, nil)
	g.session(g.collected, sessB, map[string]any{"session_kind": "subagent", "agent_name": "general-purpose"},
		g.lines(sessB).user("EXCERPT", 0).reply("CHILD-REPLY").done(prompt2, usage("grok-4.7-build", 2, 1, 1)).out...)
	g.session(g.excluded, sessC, map[string]any{"session_kind": "subagent"}, g.lines(sessC).user("OTHER", 0).done(prompt3, usage("m", 1, 1, 1)).out...)
	g.session(g.collected, sessD, map[string]any{"session_kind": "subagent"}, g.lines(sessD).user("ORPHAN", 0).out...)
	files := g.discover()
	if _, ok := files[sessD]; ok {
		t.Error("a subagent whose parent is gone was discovered")
	}
	if f := files[sessB]; f.ParentSessionID != sessA || f.OneWayParent {
		t.Fatalf("child = %+v", f)
	}
	child := g.mustUpload(sessB)
	if text := sentText(child); !strings.Contains(text, "EXCERPT") || !strings.Contains(text, "CHILD-REPLY") {
		t.Error("a child's content did not leave")
	}
	start := named(child, semconv.TermaSessionStartEvent)
	if len(start) != 1 || start[0].str(semconv.TermaSessionParentIDKey) != sessA || start[0].str(semconv.GenAIAgentNameKey) != "reviewer" {
		t.Errorf("start = %+v", start)
	}
	if u := named(child, semconv.TermaUserMessageEvent); len(u) != 1 || u[0].str(semconv.GenAIAgentNameKey) != "reviewer" {
		t.Errorf("child prompt = %+v", u)
	}
	for _, r := range child {
		if r.native && r.str(semconv.TermaSessionParentIDKey) != sessA {
			t.Errorf("%s lacks the parent link", r.name)
		}
	}
	if n, _ := g.count(sessB); n != len(child) {
		t.Errorf("planning counted %d, upload sent %d", n, len(child))
	}
	if segs := g.segments(sessC); len(segs) == 0 || segs[0].Cwd != g.excluded {
		t.Error("a child in another checkout did not route by its own folder")
	}
	recs := g.mustUpload(sessA)
	calls := named(recs, semconv.TermaSubagentCallEvent)
	if len(calls) != 2 || calls[0].str(semconv.TermaAgentIDKey) != sessB || calls[0].str(semconv.TermaOperationStatusKey) != "async_launched" {
		t.Errorf("subagent calls = %+v", calls)
	}
	ends := named(recs, semconv.TermaSubagentEndEvent)
	if len(ends) != 1 || ends[0].str(semconv.TermaOperationStatusKey) != "aborted" {
		t.Errorf("subagent ends = %+v", ends)
	}
	if !strings.Contains(sentText(recs), "PARENT-PROMPT") {
		t.Error("the parent's prompt did not leave")
	}
	if os.Getuid() != 0 {
		blocked := filepath.Join(g.sessions, "blocked")
		if err := os.MkdirAll(blocked, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(blocked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(blocked, 0o755) })
		start := named(g.mustUpload(sessB), semconv.TermaSessionStartEvent)
		if len(start) != 1 || start[0].str(semconv.TermaSessionParentIDKey) != sessA || start[0].str(semconv.GenAIAgentNameKey) != "reviewer" ||
			start[0].at != uint64(g.at.Add(5*time.Second).UnixNano()) {
			t.Errorf("an unreadable sibling folder broke a child's parent link: %+v", start)
		}
	}
}

func TestGrokHistoryKeepsTheFirstChildEnd(t *testing.T) {
	g := newGrokRig(t)
	parent := g.lines(sessA).user("p", 0).
		tool("call-s", toolSpawnSubagent, map[string]any{"prompt": "go"}, map[string]any{"type": "Text", "text": "Subagent started in background.\nsubagent_id: " + sessB}, "").
		add(map[string]any{"sessionUpdate": "subagent_finished", "child_session_id": sessB, "status": "completed", "duration_ms": 1456}).
		tool("call-o", toolTaskOutput, map[string]any{"task_ids": []string{sessB}}, map[string]any{"type": "TaskOutput", "Result": map[string]any{"task_id": sessB, "status": "completed", "exit_code": 0, "duration_secs": 1}}, "").
		done(prompt1, usage("m", 1, 1, 1))
	pdir := g.session(g.collected, sessA, nil, parent.out...)
	g.meta(pdir, sessA, sessB, nil)
	recs := g.mustUpload(sessA)
	ends := named(recs, semconv.TermaSubagentEndEvent)
	if len(ends) != 1 || ends[0].num(semconv.TermaOperationDurationMsKey) != 1456 {
		t.Errorf("ends = %+v", ends)
	}
	if n, _ := g.count(sessA); n != len(recs) {
		t.Errorf("planning counted %d, upload sent %d", n, len(recs))
	}
}

func TestGrokHistoryReviewRegressions(t *testing.T) {
	g := newGrokRig(t)
	file := filepath.Join(g.collected, "file.txt")
	edit := g.lines(sessA).user("p", 0)
	edit.add(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "call-e", "rawInput": map[string]any{"file_path": "file.txt", "old_string": "a", "new_string": "b"},
		"_meta": map[string]any{"x.ai/tool": map[string]any{"name": "search_replace"}}})
	edit.add(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call-e", "locations": []any{map[string]any{"path": file}}})
	edit.add(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call-e", "status": "completed",
		"rawOutput": map[string]any{"type": "SearchReplace", "EditsApplied": map[string]any{"tool_output_for_prompt": "ok"}}})
	edit.done(prompt1, usage("m", 1, 1, 1))
	g.session(g.collected, sessA, nil, edit.out...)
	recs := g.mustUpload(sessA)
	if touched := named(recs, semconv.TermaFilesTouchedEvent); len(touched) != 1 || named(recs, "grok_code.tool_result")[0].str("file_path") != file {
		t.Errorf("a relative edit with an absolute location lost its file: %d touched", len(touched))
	}
	if n, _ := g.count(sessA); n != len(recs) {
		t.Errorf("planning counted %d, upload sent %d", n, len(recs))
	}
	up := g.lines(sessD).user("p", 0)
	up.add(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "call-u", "rawInput": map[string]any{"file_path": "../file.txt", "old_string": "a", "new_string": "b"},
		"_meta": map[string]any{"x.ai/tool": map[string]any{"name": "search_replace"}}})
	up.add(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call-u", "locations": []any{map[string]any{"path": file}}})
	up.add(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call-u", "status": "completed",
		"rawOutput": map[string]any{"type": "SearchReplace", "EditsApplied": map[string]any{"tool_output_for_prompt": "ok"}}})
	up.done(prompt1, usage("m", 1, 1, 1))
	sub := filepath.Join(g.collected, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	g.session(sub, sessD, nil, up.out...)
	upRecs := g.mustUpload(sessD)
	if touched := named(upRecs, semconv.TermaFilesTouchedEvent); len(touched) != 1 || named(upRecs, "grok_code.tool_result")[0].str("file_path") != file {
		t.Errorf("a ../ edit with an absolute location lost its file: %d touched", len(touched))
	}

	damaged := g.lines(sessB).user("FIRST", 0).done(prompt1, usage("m", 1, 1, 1))
	damaged.out = append(damaged.out, `{"params":{"update":{"sessionUpdate":"tool_call_update","rawOutput":`)
	damaged.user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessB, nil, damaged.out...)
	if text := sentText(g.mustUpload(sessB)); !strings.Contains(text, "LATER") || !strings.Contains(text, "FIRST") {
		t.Error("a damaged line stopped the rest of the session")
	}

	numeric := g.lines(sessE).user("FIRST", 0).done(prompt1, usage("m", 1, 1, 1))
	numeric.out = append(numeric.out, `{"timestamp":1,"params":{"_meta":{"eventId":"`+sessE+`-90"},"update":{"sessionUpdate":"tool_call_update","toolCallId":7,"status":"completed"}}}`)
	numeric.user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessE, nil, numeric.out...)
	if numRecs := g.mustUpload(sessE); len(named(numRecs, "grok_code.api_request")) != 2 || !strings.Contains(sentText(numRecs), "LATER") {
		t.Error("a mistyped update stopped the rest of the session")
	}

	late := g.lines(sessC).user("FIRST", 0)
	late.add(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "call-g", "rawInput": map[string]any{"pattern": "x"}, "_meta": map[string]any{"x.ai/tool": map[string]any{"name": "grep"}}})
	late.done(prompt1, usage("m", 1, 1, 1))
	late.add(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call-g", "status": "completed",
		"rawOutput": map[string]any{"type": "GrepSearch", "file_matches": []any{map[string]any{"path": file}}}})
	late.user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessC, nil, late.out...)
	if lateRecs := g.mustUpload(sessC); len(named(lateRecs, "grok_code.tool_result")) != 1 {
		t.Error("a tool that finished after its turn was lost")
	}
}
