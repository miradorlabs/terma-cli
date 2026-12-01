package grok

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestGrokHistoryCrossOrgMatrix(t *testing.T) {
	g := newGrokRig(t)
	nested := filepath.Join(g.collected, "vendor", "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(g.excluded, ".git"), filepath.Join(nested, ".git")); err != nil {
		t.Fatal(err)
	}
	g.excluded = nested
	excludedFile := filepath.Join(nested, "secret.go")
	if err := os.WriteFile(excludedFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(nested, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(nested, "sub"), filepath.Join(g.collected, "lnk")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nested, filepath.Join(g.collected, "[team]")); err != nil {
		t.Fatal(err)
	}
	hookruntest.WriteFile(t, nested, "release notes.md", "x")
	hookruntest.WriteFile(t, g.collected, "t/secret.go", "x")
	for _, dir := range []string{filepath.Join(g.none, "many"), filepath.Join(g.collected, "many")} {
		for i := range grokGlobMax + 5 {
			hookruntest.WriteFile(t, dir, "f"+strconv.Itoa(i), "x")
		}
	}
	for _, tc := range []struct {
		name    string
		tool    string
		input   map[string]any
		output  any
		taint   bool
		content bool
	}{
		{"read in the collected repo", "read_file", map[string]any{"target_file": filepath.Join(g.collected, "file.txt")}, nil, false, true},
		{"read in a nested excluded clone", "read_file", map[string]any{"target_file": excludedFile}, nil, true, false},
		{"read a loose file", "read_file", map[string]any{"target_file": filepath.Join(g.none, "file.txt")}, nil, false, false},
		{"read a deleted /tmp-style file", "read_file", map[string]any{"target_file": filepath.Join(g.none, "gone.md")}, nil, false, false},
		{"read a deleted folder under home", "read_file", map[string]any{"target_file": filepath.Join(g.home, "orgB", "x", ".env")}, nil, true, false},
		{"read a deleted feature folder in the repo", "read_file", map[string]any{"target_file": filepath.Join(g.collected, "pkg", "new", "x.go")}, nil, false, false},
		{"read with no path", "read_file", map[string]any{"limit": 3}, nil, true, false},
		{"read another user's home", "read_file", map[string]any{"target_file": "~bob/x"}, nil, true, false},
		{"grep a match in the excluded clone", "grep", map[string]any{"pattern": "x", "path": g.collected}, map[string]any{"type": "GrepSearch", "file_matches": []any{map[string]any{"path": excludedFile}}}, true, false},
		{"grep with output but no file list", "grep", map[string]any{"pattern": "x"}, map[string]any{"type": "GrepSearch", "stdout": []int{60, 61}}, true, false},
		{"grep in the repo", "grep", map[string]any{"pattern": "x"}, map[string]any{"type": "GrepSearch", "file_matches": []any{map[string]any{"path": filepath.Join(g.collected, "file.txt")}}}, false, true},
		{"list a repo holding the excluded clone", "list_dir", map[string]any{"target_directory": g.collected},
			map[string]any{"type": "ListDir", "Content": map[string]any{"absolute_root_path": g.collected, "content": "- " + g.collected + "/\n  - vendor/\n    - nested/\n      - secret.go\n"}}, true, false},
		{"git diff a ref", "run_terminal_command", map[string]any{"command": "git diff origin/main && go test -run TestA/sub ./..."}, nil, false, true},
		{"curl a URL", "run_terminal_command", map[string]any{"command": "curl -s https://example.com/a/b 2>/dev/null"}, nil, false, true},
		{"cat the excluded clone", "run_terminal_command", map[string]any{"command": `cat "` + excludedFile + `"`}, nil, true, false},
		{"cd into the excluded clone", "run_terminal_command", map[string]any{"command": "cd vendor/nested && ls"}, nil, true, false},
		{"git -C the excluded clone", "run_terminal_command", map[string]any{"command": "git -C" + g.excluded + " log"}, nil, true, false},
		{"glob the excluded clone", "run_terminal_command", map[string]any{"command": "ls " + g.excluded + "/*.go"}, nil, true, false},
		{"glob a missing folder under home", "run_terminal_command", map[string]any{"command": "cat ~/orgB/*.go"}, nil, true, false},
		{"shell in a loose folder", "run_terminal_command", map[string]any{"command": "ls"}, map[string]any{"type": "Bash", "current_dir": g.none, "exit_code": 0, "output": "x"}, false, false},
		{"unreadable shell input", "run_terminal_command", map[string]any{"cmd": 1}, nil, true, false},
		{"an MCP tool naming the excluded clone", "use_tool", map[string]any{"tool_name": "x", "tool_input": map[string]any{"q": excludedFile}}, nil, true, false},
		{"an unknown tool naming home", "mystery", map[string]any{"where": "~/orgB/notes"}, nil, true, false},
		{"glob across folders into the clone", "run_terminal_command", map[string]any{"command": "cat " + g.collected + "/*/*/secret.go"}, nil, true, false},
		{"relative glob into the clone", "run_terminal_command", map[string]any{"command": "cat vendor/*/secret.go"}, nil, true, false},
		{"a glob in the first folder", "run_terminal_command", map[string]any{"command": "cat */nested/secret.go"}, nil, true, false},
		{"a for loop over the clone", "run_terminal_command", map[string]any{"command": "for f in " + g.excluded + "/*.go; do head \"$f\"; done"}, nil, true, false},
		{"a partial word into the clone", "run_terminal_command", map[string]any{"command": `cat vendor/nested/"$F"`}, nil, true, false},
		{"a glob too big to check in a loose folder", "run_terminal_command", map[string]any{"command": "cat " + filepath.Join(g.none, "many") + "/*"}, nil, true, false},
		{"a glob too big to check in the repo", "run_terminal_command", map[string]any{"command": "rm many/*"}, nil, true, false},
		{"through a link and back up", "read_file", map[string]any{"target_file": "lnk/../secret.go"}, nil, true, false},
		{"an MCP tool with a relative path into the clone", "use_tool", map[string]any{"tool_name": "x", "tool_input": map[string]any{"path": "vendor/nested/secret.go"}}, nil, true, false},
		{"glob output listing the clone", "glob", map[string]any{"pattern": "**/*.go"}, map[string]any{"type": "Glob", "content": "vendor/nested/secret.go"}, true, false},
		{"a file URL with a query", "run_terminal_command", map[string]any{"command": `open "file://` + filepath.Join(g.collected, "file.txt") + `?tab=1#s[0]"`}, nil, false, true},
		{"a two-level glob that overflows", "run_terminal_command", map[string]any{"command": "cat */*"}, nil, true, false},
		{"a glob through the clone to a deleted file", "run_terminal_command", map[string]any{"command": "cat vendor/*/deleted.txt"}, nil, true, false},
		{"a quoted bracket folder into the clone", "run_terminal_command", map[string]any{"command": "cat '[team]/secret.go'"}, nil, true, false},
		{"an MCP batch with a nested relative path", "use_tool", map[string]any{"tool_name": "x", "tool_input": map[string]any{"items": []any{map[string]any{"path": "vendor/nested/secret.go"}}}}, nil, true, false},
		{"glob output with a spaced name in the clone", "glob", map[string]any{"pattern": "**/*.md"}, map[string]any{"type": "Glob", "content": "vendor/nested/release notes.md"}, true, false},
		{"output of an unknown task", toolTaskOutput, map[string]any{"task_ids": []string{"t-unknown"}}, map[string]any{"type": "TaskOutput", "Result": map[string]any{"task_id": "t-unknown"}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := tc.output
			if out == nil {
				out = map[string]any{"type": "Text", "text": "TOOL-OUTPUT"}
			}
			l := g.lines(sessA).user("FIRST-PROMPT", 0).
				tool("call-0", "read_file", map[string]any{"target_file": filepath.Join(g.collected, "file.txt")}, map[string]any{"type": "ReadFile", "FileContent": map[string]any{"content": "EARLIER-OUTPUT"}}, "").
				tool("call-1", tc.tool, tc.input, out, "").reply("FIRST-REPLY").done(prompt1, usage("grok-4.7-build", 3, 1, 1)).
				user("LATER-PROMPT", 0).reply("LATER-REPLY").done(prompt2, usage("grok-4.7-build", 3, 1, 1))
			g.session(g.collected, sessA, nil, l.out...)
			recs := g.mustUpload(sessA)
			text := sentText(recs)
			for _, s := range []string{"FIRST-PROMPT", "LATER-PROMPT", "FIRST-REPLY", "LATER-REPLY", "EARLIER-OUTPUT", "TITLE-"} {
				if strings.Contains(text, s) == tc.taint {
					t.Errorf("%s sent = %v with taint %v", s, strings.Contains(text, s), tc.taint)
				}
			}
			if got := strings.Contains(text, "TOOL-OUTPUT"); tc.output == nil && got != tc.content {
				t.Errorf("tool content sent = %v, want %v", got, tc.content)
			}
			if strings.Contains(text, "secret.go") && tc.taint {
				t.Error("the excluded file's name left")
			}
			if len(named(recs, "grok_code.api_request")) != 2 || len(named(recs, "grok_code.tool_result")) != 2 {
				t.Error("metadata records were dropped")
			}
		})
	}
}

func TestGrokHistorySkipsAWorkspaceThatIsNotCollected(t *testing.T) {
	g := newGrokRig(t)
	l := g.lines(sessA).user("p", 0).done(prompt1, usage("m", 1, 1, 1))
	gone := filepath.Join(g.excluded, "worktrees", "gone")
	g.session(gone, sessA, map[string]any{"git_remotes": []string{g.remote(g.collected)}}, l.out...)
	g.session(g.excluded, sessB, nil, g.lines(sessB).user("p", 0).done(prompt1, usage("m", 1, 1, 1)).out...)
	for _, id := range []string{sessA, sessB} {
		if recs := g.mustUpload(id); len(recs) != 0 {
			t.Errorf("%s sent %d records", id, len(recs))
		}
		if n, _ := g.count(id); n == 0 {
			t.Errorf("planning counted nothing for %s", id)
		}
	}
	if recs, _ := g.readWith(sessA, agents.HistoryReadOptions{IncludeSupplemental: true}); len(recs) != 0 {
		t.Error("no routing sent records")
	}
}

func TestGrokHistorySubagents(t *testing.T) {
	g := newGrokRig(t)
	spawn := func(child string) map[string]any {
		return map[string]any{"type": "Text", "text": "Subagent started in background.\nsubagent_id: " + child + "\nmore"}
	}
	parent := g.lines(sessA).user("PARENT-PROMPT", 0).
		tool("call-x", "read_file", map[string]any{"target_file": filepath.Join(g.excluded, "file.txt")}, nil, "").
		tool("call-s", toolSpawnSubagent, map[string]any{"prompt": "EXCERPT"}, spawn(sessB), "").
		add(map[string]any{"sessionUpdate": "subagent_spawned", "child_session_id": sessB, "subagent_type": "general-purpose"}).
		tool("call-t", toolSpawnSubagent, map[string]any{"prompt": "go"}, spawn(sessC), "").
		add(map[string]any{"sessionUpdate": "subagent_spawned", "child_session_id": sessC}).
		done(prompt1, usage("grok-4.7-build", 3, 1, 1)).
		add(map[string]any{"sessionUpdate": "subagent_finished", "child_session_id": sessB, "status": "cancelled", "duration_ms": 30})
	pdir := g.session(g.collected, sessA, nil, parent.out...)
	g.meta(pdir, sessA, sessB, nil)
	g.meta(pdir, sessA, sessC, map[string]any{"child_cwd": g.excluded})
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
	text := sentText(child)
	if strings.Contains(text, "EXCERPT") || strings.Contains(text, "CHILD-REPLY") {
		t.Error("a child launched after its parent read another team's file sent content")
	}
	start := named(child, semconv.TermaSessionStartEvent)
	if len(start) != 1 || start[0].str(semconv.TermaSessionParentIDKey) != sessA || start[0].str(semconv.GenAIAgentNameKey) != "general-purpose" {
		t.Errorf("start = %+v", start)
	}
	if u := named(child, semconv.TermaUserMessageEvent); len(u) != 1 || u[0].str(semconv.GenAIAgentNameKey) != "general-purpose" {
		t.Errorf("child prompt = %+v", u)
	}
	for _, r := range child {
		if r.native && r.str(semconv.TermaSessionParentIDKey) != sessA {
			t.Errorf("%s lacks the parent link", r.name)
		}
	}
	if recs, _ := g.readWith(sessB, agents.HistoryReadOptions{IncludeSupplemental: true, RoutesWith: policyRoutes(g.pol), ParentPresent: func(string) bool { return false }}); len(recs) != 0 {
		t.Error("a child was sent before its parent")
	}
	if recs := g.mustUpload(sessC); len(recs) != 0 {
		t.Error("a child in another team's checkout was sent")
	}
	recs := g.mustUpload(sessA)
	calls := named(recs, semconv.TermaSubagentCallEvent)
	if len(calls) != 1 || calls[0].str(semconv.TermaAgentIDKey) != sessB || calls[0].str(semconv.TermaOperationStatusKey) != "async_launched" {
		t.Errorf("subagent calls = %+v", calls)
	}
	ends := named(recs, semconv.TermaSubagentEndEvent)
	if len(ends) != 1 || ends[0].str(semconv.TermaOperationStatusKey) != "aborted" {
		t.Errorf("subagent ends = %+v", ends)
	}
	if strings.Contains(sentText(recs), "PARENT-PROMPT") {
		t.Error("the parent's prompt left after it read another team's file")
	}
}

func TestGrokHistoryTaintsAParentThroughItsChild(t *testing.T) {
	g := newGrokRig(t)
	parent := g.lines(sessA).user("PARENT-PROMPT", 0).
		tool("call-s", toolSpawnSubagent, map[string]any{"prompt": "go"}, map[string]any{"type": "SubagentCompleted", "subagent_id": sessB, "subagent_type": "explore", "duration_ms": 5, "output": "CHILD-SAW"}, "").
		reply("PARENT-REPLY").done(prompt1, usage("m", 1, 1, 1))
	pdir := g.session(g.collected, sessA, nil, parent.out...)
	g.meta(pdir, sessA, sessB, nil)
	grand := g.lines(sessB).user("go", 0).
		tool("call-g", "read_file", map[string]any{"target_file": filepath.Join(g.excluded, "file.txt")}, nil, "").done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessB, map[string]any{"session_kind": "subagent"}, grand.out...)
	recs := g.mustUpload(sessA)
	text := sentText(recs)
	if strings.Contains(text, "CHILD-SAW") || strings.Contains(text, "PARENT-REPLY") {
		t.Error("a parent whose child read another team's file sent content")
	}
	if calls := named(recs, semconv.TermaSubagentCallEvent); len(calls) != 1 || calls[0].str(semconv.GenAIAgentNameKey) != "explore" {
		t.Errorf("a same-team child's call was dropped: %+v", calls)
	}
	if err := os.Remove(filepath.Join(g.sessions, groupName(g.collected), sessB, grokUpdatesName)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sentText(g.mustUpload(sessA)), "PARENT-REPLY") {
		t.Error("a parent whose child transcript is missing sent content")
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
	if n, _ := g.count(sessA); n < len(recs) {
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
	if text := sentText(g.mustUpload(sessB)); strings.Contains(text, "LATER") || !strings.Contains(text, "FIRST") {
		t.Error("a damaged line did not switch the rest of the session to metadata only")
	}

	numeric := g.lines(sessE).user("FIRST", 0).done(prompt1, usage("m", 1, 1, 1))
	numeric.out = append(numeric.out, `{"timestamp":1,"params":{"_meta":{"eventId":"`+sessE+`-90"},"update":{"sessionUpdate":"tool_call_update","toolCallId":7,"status":"completed"}}}`)
	numeric.user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessE, nil, numeric.out...)
	numRecs := g.mustUpload(sessE)
	if text := sentText(numRecs); strings.Contains(text, "LATER") || !strings.Contains(text, "FIRST") || len(named(numRecs, "grok_code.api_request")) != 2 {
		t.Error("a mistyped update did not switch the rest of the session to metadata only")
	}

	late := g.lines(sessC).user("FIRST", 0)
	late.add(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "call-g", "rawInput": map[string]any{"pattern": "x"}, "_meta": map[string]any{"x.ai/tool": map[string]any{"name": "grep"}}})
	late.done(prompt1, usage("m", 1, 1, 1))
	late.add(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call-g", "status": "completed",
		"rawOutput": map[string]any{"type": "GrepSearch", "file_matches": []any{map[string]any{"path": filepath.Join(g.excluded, "file.txt")}}}})
	late.user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessC, nil, late.out...)
	if text := sentText(g.mustUpload(sessC)); strings.Contains(text, "LATER") {
		t.Error("a tool that finished after its turn was not checked")
	}

	if os.Getuid() != 0 {
		blocked := filepath.Join(g.sessions, "blocked")
		if err := os.MkdirAll(blocked, 0o755); err != nil {
			t.Fatal(err)
		}
		files := g.discover()
		if err := os.Chmod(blocked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(blocked, 0o755) })
		f := files[sessA]
		if err := (Agent{}).ReadHistory(context.Background(), f, agents.HistoryReadOptions{}, func(agents.HistorySegment) error { return nil }); err != nil {
			t.Errorf("an unreadable sibling folder blocked a session: %v", err)
		}
	}
}

func TestGrokHistoryOrdinaryGlobsKeepContent(t *testing.T) {
	g := newGrokRig(t)
	for i := range 300 {
		if err := os.MkdirAll(filepath.Join(g.collected, "web", "node_modules", "p"+strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hookruntest.WriteFile(t, g.collected, "a/sub/x.go", "x")
	hookruntest.WriteFile(t, g.collected, "main.go", "x")
	hookruntest.WriteFile(t, g.collected, "a/pkg/y.go", "x")
	hookruntest.WriteFile(t, g.collected, "Makefile", "x")
	if err := os.MkdirAll(filepath.Join(g.home, ".cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(g.collected, "t2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(g.excluded, "file.txt"), filepath.Join(g.collected, "t2", "bundle.tar")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, command string
		content       bool
	}{
		{"a quoted node_modules glob", "find . -path '*/node_modules/*' -prune -o -name '*.go' -print", true},
		{"rg with a glob flag", "rg -g '!**/dist/*' --glob=*.go foo", true},
		{"grep with an include flag", "grep -r --include='*.go' -e 'a[b' .", true},
		{"a glob in the working folder", "cat *.go", true},
		{"a glob whose middle part is a file somewhere", "ls */src/*.ts", true},
		{"cd into the repo", "cd a/sub && cat x.go", true},
		{"rg with an attached glob", "rg -g'*.go' foo", true},
		{"a subshell cd then a relative read", "(cd a/sub && cat ../pkg/y.go)", true},
		{"a test name with slashes", "go test -run=TestA/b/c ./...", true},
		{"ldflags with a package path", `go build -ldflags="-X github.com/org/repo/pkg.V=1" ./...`, true},
		{"a sed expression", "sed -e's~/a~/b~g' main.go", true},
		{"an include path", "cc -Ivendor/include/project main.go", true},
		{"an include path whose tail looks absolute", "cc -Igo/include/project main.go", true},
		{"a forwarded URL flag", "npm run fetch -- --url=https://example.com/api", true},
		{"a plain URL", "curl -s https://example.com/a/b/c", true},
		{"a heredoc and comment naming API routes", "cat <<'EOF'\n/api/v1/users\nEOF\nls # see /api/v2", true},
		{"a commit message naming a missing home path", "git commit -m 'docs: read settings from ~/.myapp/config.yaml'", true},
		{"a docker volume into /root", "docker run --rm -v ~/.cache:/root/.cache alpine true", true},
		{"git -C with a quoted pathspec glob", "git -C a add './sub/*.go'", true},
		{"a forwarded test pattern", "npm test -- --testPathPattern=pkg/foo", true},
		{"git -C a folder then a relative parent path", "git -C a/sub diff ../pkg/y.go", true},
		{"cd into a folder then a parent glob", "cd a/sub && ls ../*", true},
		{"a glob before cd to the parent", "ls * && cd ..", true},
		{"a huge brace expansion", "echo {1..20000}", true},
		{"a background cd", "{ cd a; } & cat main.go", true},
		{"a guarded cd then a parent glob", "test -d a && cd a && ls ../*", true},
		{"grep context lines", "grep -C 3 foo main.go", true},
		{"make -f a parent Makefile then -C", "make -f ../Makefile -C a", true},
		{"pushd after an exit", "exit 1 && pushd .. && cat x", true},
		{"an else branch that exits, then a parent file", "if [ -d a ]; then cd a; else exit 1; fi; cat ../main.go", true},
		{"cd or exit, then a parent file", "cd a || exit 1; cat ../main.go", true},
		{"go -C into a folder, then a parent file", "go -C a test ../main.go", true},
		{"a while loop that cds in its condition", "while test -d a && cd a; do ls ../*; done", true},
		{"tar with -C and an attached archive", "tar -c -C t2 --file=bundle.tar README", true},
		{"mkdir, cd, then a parent file", "mkdir -p a && cd a && cat ../main.go", true},
		{"cd to the parent and back, then a glob", "cd .. && cd " + g.collected + " && ls *", true},
		{"if and else both cd, then a parent file", "if [ -d a ]; then cd a; else cd a; fi; cat ../main.go", true},
		{"a guarded cd into build then cmake", "if [ -d a ]; then cd a; fi; cmake .. && make", true},
		{"a loop over folders", "for d in */; do cd \"$d\"; git status; cd ..; done", true},
		{"a very long flag word", "curl -d" + strings.Repeat("a", 60000) + " https://example.com", true},
		{"an attached commit message", "git commit -m'move api/v1 to pkg'", true},
		{"a long cd chain", strings.Repeat("cd a && cd .. && ", 20) + "ls", true},
		{"a glob through folders that lack the middle part", "cat */sub/*.go", true},
		{"a regex operand that names nothing", "grep -rE '^[a-z]+/v1' .", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := g.lines(sessA).user("FIRST", 0).
				tool("call-1", "run_terminal_command", map[string]any{"command": tc.command}, map[string]any{"type": "Text", "text": "TOOL-OUTPUT"}, "").
				done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
			g.session(g.collected, sessA, nil, l.out...)
			text := sentText(g.mustUpload(sessA))
			if !strings.Contains(text, "LATER") || !strings.Contains(text, "TITLE-") {
				t.Error("an ordinary glob switched the session to metadata only")
			}
			if strings.Contains(text, "TOOL-OUTPUT") != tc.content {
				t.Errorf("tool content sent = %v, want %v", !tc.content, tc.content)
			}
		})
	}
}

func TestGrokHistoryE2EGlobProbes(t *testing.T) {
	g := newGrokRig(t)
	link := func(target, name string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(g.collected, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(g.collected, name)); err != nil {
			t.Fatal(err)
		}
	}
	hookruntest.WriteFile(t, g.excluded, "ORG2_SECRET.go", "x")
	link(g.excluded, "[team]")
	link(g.excluded, "[unclosed")
	link(g.excluded, "gp/x/[team]")
	for i := range grokGlobMax + 5 {
		hookruntest.WriteFile(t, filepath.Join(g.collected, "d1"), "f"+strconv.Itoa(i), "x")
		hookruntest.WriteFile(t, filepath.Join(g.collected, "od", "d1"), "f"+strconv.Itoa(i), "x")
	}
	link(filepath.Join(g.excluded, "file.txt"), "od/d2/secret.txt")
	for i := range 300 {
		hookruntest.WriteFile(t, filepath.Join(g.collected, "d3"), "f"+strconv.Itoa(i), "x")
	}
	link(filepath.Join(g.excluded, "file.txt"), "d2/secret.txt")
	link(filepath.Join(g.excluded, "file.txt"), "d3/zz_secret.txt")
	link(g.excluded, "z")
	link(g.excluded, "ext")
	link(g.excluded, "archives")
	link(g.excluded, "build/shared")
	arms := ""
	for i := 1; i <= grokShellDirsMax+2; i++ {
		if err := os.MkdirAll(filepath.Join(g.collected, "c"+strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
		arms += "k" + strconv.Itoa(i) + ") cd c" + strconv.Itoa(i) + ";; "
	}
	link(filepath.Join(g.excluded, "file.txt"), "c9/config.json")
	link(filepath.Join(g.excluded, "file.txt"), "build/bundle.tar")
	if err := os.Symlink(g.excluded, filepath.Join(g.none, "Team B")); err != nil {
		t.Fatal(err)
	}
	link(filepath.Join(g.none, "gone"), "dd/x")
	hookruntest.WriteFile(t, g.collected, "b/file.txt", "x")
	sibling := filepath.Base(g.excluded)
	for _, tc := range []struct{ name, command string }{
		{"probe A: a deleted leaf in a bracket folder", "cat '[team]/missing.txt'"},
		{"probe B: a quoted bracket folder then a glob", "cat '[team]'/*.go"},
		{"probe C: an unclosed bracket folder", "cat '[unclosed/*.go'"},
		{"a bracket folder inside a wildcard", "cat gp/*/[team]/*.go"},
		{"probe D: an overflowing two-level glob", "cat od/*/*"},
		{"an overflowing one-folder glob", "cat d1/*"},
		{"a link past the 256th entry", "cat d3/*"},
		{"a negated bracket glob", "cat [!b]/file.txt"},
		{"cd to the parent, then a sibling checkout", "cd .. && cat " + sibling + "/file.txt"},
		{"a subshell cd", "(cd .. && head " + sibling + "/file.txt)"},
		{"pushd to the parent", "pushd .. && cat " + sibling + "/file.txt && popd"},
		{"tar -C the parent", "tar -C .. -cf - " + sibling + "/file.txt"},
		{"a brace word naming the other checkout", "cat {" + g.excluded + "/file.txt,README}"},
		{"a relative brace word", "cat {../" + sibling + "/file.txt,README}"},
		{"an attached relative -C", "make -Cext"},
		{"an attached path in combined flags", "tar -xf" + g.excluded + "/file.txt"},
		{"a path after --", "grep -- -e " + g.excluded + "/file.txt"},
		{"a dangling link after a wildcard", "cat dd/*/secret.go"},
		{"an unparseable command", `cat "` + g.excluded + `/file.txt`},
		{"an attached -C to the parent", "tar -C.. -cf - " + sibling + "/file.txt"},
		{"--directory= to the parent", "tar --directory=.. -cf - " + sibling + "/file.txt"},
		{"cd -- to the parent", "(cd -- .. && cat " + sibling + "/file.txt)"},
		{"cd -P to the parent", "(cd -P .. && cat " + sibling + "/file.txt)"},
		{"a single-dash flag value into the clone", "go test -coverprofile=ext/cov.out ./..."},
		{"a command substitution in a heredoc", "cat <<EOF\n$(cat ../" + sibling + "/file.txt)\nEOF"},
		{"an array assignment", "files=(" + g.excluded + "/file.txt) && cat \"${files[@]}\""},
		{"cd inside an if body", "if true; then cd ..; cat " + sibling + "/file.txt; fi"},
		{"cd - back to the parent", "cd .. && cd " + filepath.Base(g.collected) + " && cd - && cat " + sibling + "/file.txt"},
		{"cumulative tar -C", "tar -C .. -C " + sibling + " -cf - file.txt"},
		{"a long tar bundle with a path", "tar -tzvf" + g.excluded + "/file.txt"},
		{"a parameter default naming the clone", `cat "${X:-` + g.excluded + `/file.txt}"`},
		{"a forwarded flag value after --", "cargo run -- --config=" + g.excluded + "/file.txt"},
		{"a bundled flag with a glob into the clone", "cat -n" + g.excluded + "/*.txt"},
		{"a tar archive read from the starting folder", "tar -C build -xOf archives/input.tar"},
		{"env before make -C", "env CI=1 make -C build -f shared/rules.mk"},
		{"env -- before make -C", "env -- make -C build -f shared/rules.mk"},
		{"env -C before make", "env -C build make -f shared/rules.mk"},
		{"make -f before -C", "make -f shared/rules.mk -C build"},
		{"make --file= before -C", "make --file=shared/rules.mk -C build"},
		{"env -C then a tar archive", "env -C build tar -tf bundle.tar"},
		{"timeout before a bundled tar -C", "timeout 60 tar -xzvC .. -f x.tgz " + sibling + "/file.txt"},
		{"timeout with a fractional duration", "timeout .5 tar -xzvC .. -f x.tgz " + sibling + "/file.txt"},
		{"a path after exit", "exit 0\ncat " + g.excluded + "/file.txt"},
		{"a read after command -v exit", "command -v exit; cat ext/file.txt"},
		{"a read after env exit", "env exit; cat ext/file.txt"},
		{"a make glob expanded by the shell", "make -f ext/*.txt -C build"},
		{"a make glob after -C", "make -C build ext/*.txt"},
		{"a glob after env -C", "env -C build echo ext/*.txt"},
		{"a path in a quoted heredoc", "cat > list.txt <<'EOF'\n" + g.excluded + "/file.txt\nEOF"},
		{"a path in a comment", "ls # see " + g.excluded + "/file.txt"},
		{"a backticked path in a quoted heredoc", "cat > notes.md <<'EOF'\nsee `" + g.excluded + "/file.txt`\nEOF"},
		{"a sibling path after cd then exit in a chain", "cd ..; exit 1 && cat " + sibling + "/file.txt"},
		{"a sibling path after two exits", "cd ..; exit 0; exit 1; cat " + sibling + "/file.txt"},
		{"a PATH entry into the clone", "export PATH=\"$PATH:" + g.excluded + "/bin\""},
		{"a file URL in a comment", "ls # see file://" + g.excluded + "/file.txt"},
		{"a PATH list in a quoted heredoc", "cat > s.sh <<'EOF'\nPATH=/usr/bin:" + g.excluded + "/bin\nEOF"},
		{"a code span with a space", "cat > n.md <<'EOF'\nsee `" + g.none + "/Team B/file.txt`\nEOF"},
		{"a percent-encoded file URL", "ls # file://" + g.none + "/Team%20B/file.txt"},
		{"an autolink in a quoted heredoc", "cat > n.md <<'EOF'\n<" + g.excluded + "/file.txt>\nEOF"},
		{"a comma-separated path list", "tool --files=" + g.collected + "/main.go," + g.excluded + "/file.txt"},
		{"a bracketed path in a quoted heredoc", "cat <<'EOF'\n[" + g.excluded + "]\nEOF"},
		{"a read after command -pv exit", "command -pv exit; cat ext/file.txt"},
		{"a sibling path after cd then exit", "cd ..; exit 0; cat " + sibling + "/file.txt"},
		{"a sibling path after exec", "cd ..; exec true; cat " + sibling + "/file.txt"},
		{"go -C= into a folder", "go -C=build test ./shared/x_test.go"},
		{"more folders than the cap, then an extensionless name", "case x in " + arms + "esac; cat README"},
		{"nine folders, then a bare file name", "case x in a) cd c1;; b) cd c2;; c) cd c3;; d) cd c4;; e) cd c5;; f) cd c6;; g) cd c7;; h) cd c8;; *) cd c9;; esac; cat config.json"},
		{"more folders than the cap, then a bare file name", "case x in " + arms + "esac; cat settings.json"},
		{"more folders than the cap, then a glob", "case x in " + arms + "esac; cat *"},
		{"a tar member ending in f", "tar -C .. -cf out.tar conf " + sibling + "/file.txt"},
		{"env -C to the parent", "env -C .. cat " + sibling + "/file.txt"},
		{"env -- then git -C", "env -- git -C .. diff " + sibling + "/file.txt"},
		{"sudo -u then a bundled tar -C", "sudo -u root tar -xzvC .. -f x.tgz " + sibling + "/file.txt"},
		{"a block cd that fails", "{ cd build; } || cat ext/file.txt"},
		{"go -C to the parent", "go -C .. vet ./" + sibling + "/..."},
		{"pnpm -C to the parent", "pnpm -C .. exec cat " + sibling + "/file.txt"},
		{"a read in an until condition", "until cat " + sibling + "/file.txt; do cd ..; done"},
		{"a read after a failed cd", "cd build || cat ext/file.txt"},
		{"a read after a failed builtin cd", "builtin cd build || cat ext/file.txt"},
		{"a read after a failed command -- cd", "command -- cd build || cat ext/file.txt"},
		{"a read after a top-level return", "return 1; cat ext/file.txt"},
		{"a bundled tar -C", "tar -xzvC .. -f x.tgz " + sibling + "/file.txt"},
		{"a nine-arm case ending in cd", "case z in a) ;; b) ;; c) ;; d) ;; e) ;; f) ;; g) ;; h) ;; *) cd .. ;; esac; cat " + sibling + "/file.txt"},
		{"cd inside if, read after fi", "if true; then cd ..; fi; cat " + sibling + "/file.txt"},
		{"cd inside for, read after done", "for d in x; do cd ..; done; cat " + sibling + "/file.txt"},
		{"cd inside while, read after done", "while true; do cd ..; break; done; cat " + sibling + "/file.txt"},
		{"cd inside case, read after esac", "case x in x) cd .. ;; esac; cat " + sibling + "/file.txt"},
		{"a bare pushd swap", "pushd .. && pushd " + g.collected + " && pushd && cat " + sibling + "/file.txt"},
		{"builtin cd", "builtin cd .. && cat " + sibling + "/file.txt"},
		{"a substitution in a case pattern", "case x in $(cat " + g.excluded + "/file.txt)) ;; esac"},
		{"a substitution in an array index", "a[$(cat " + g.excluded + "/file.txt)]=1"},
		{"git --git-dir keeps the folder", "git --git-dir=.git diff --no-index main.go ext/file.txt"},
		{"a bundled archive under a deleted folder in the clone", "tar -tzvf" + g.excluded + "/build/gone/a.tar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := g.lines(sessA).user("FIRST", 0).
				tool("call-1", "run_terminal_command", map[string]any{"command": tc.command}, map[string]any{"type": "Text", "text": "TOOL-OUTPUT"}, "").
				reply("REPLY").done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
			g.session(g.collected, sessA, nil, l.out...)
			text := sentText(g.mustUpload(sessA))
			for _, leak := range []string{"FIRST", "REPLY", "LATER", "TOOL-OUTPUT", "TITLE-"} {
				if strings.Contains(text, leak) {
					t.Errorf("%s left", leak)
				}
			}
		})
	}
}

func TestGrokHistoryRound4Regressions(t *testing.T) {
	g := newGrokRig(t)
	hookruntest.WriteFile(t, g.collected, "main.go", "x")
	grep := g.lines(sessA).user("FIRST", 0).
		tool("call-g", "grep", map[string]any{"pattern": "x", "path": "main.go"}, map[string]any{"type": "GrepSearch", "file_matches": []any{map[string]any{"path": "main.go"}}}, "").
		done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessA, nil, grep.out...)
	if text := sentText(g.mustUpload(sessA)); !strings.Contains(text, "LATER") {
		t.Error("grep on one file in the repo switched the session to metadata only")
	}

	g.session(g.collected, sessC, map[string]any{"session_kind": "subagent"}, g.lines(sessC).user("CLEAN", 0).done(prompt1, usage("m", 1, 1, 1)).out...)
	task := g.lines(sessB).user("FIRST", 0).
		tool("call-t", toolTaskOutput, map[string]any{"task_ids": []string{sessC}},
			map[string]any{"type": "TaskOutput", "Result": map[string]any{"task_id": sessC, "status": "completed", "exit_code": 0}}, "").
		done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessB, nil, task.out...)
	recs := g.mustUpload(sessB)
	if strings.Contains(sentText(recs), "LATER") || len(named(recs, semconv.TermaSubagentEndEvent)) != 0 {
		t.Error("output of an unrelated session was taken as this session's subagent")
	}

	parent := g.lines(sessD).user("FIRST", 0).
		tool("call-s", toolSpawnSubagent, map[string]any{"prompt": "go"}, map[string]any{"type": "SubagentCompleted", "subagent_id": sessE, "output": "CHILD-SAW"}, "").
		done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	pdir := g.session(g.collected, sessD, nil, parent.out...)
	g.meta(pdir, sessD, sessE, nil)
	g.session(g.collected, sessE, map[string]any{"session_kind": "subagent", "git_remotes": []string{"https://github.com/other-org/b.git"}},
		g.lines(sessE).user("go", 0).done(prompt3, usage("m", 1, 1, 1)).out...)
	precs := g.mustUpload(sessD)
	if strings.Contains(sentText(precs), "LATER") || len(named(precs, semconv.TermaSubagentCallEvent)) != 0 {
		t.Error("a child whose recorded repository is another org's was trusted")
	}
}

func TestGrokHistoryShellDirsDoNotLeakAcrossCalls(t *testing.T) {
	g := newGrokRig(t)
	l := g.lines(sessA).user("FIRST", 0).
		tool("call-1", "run_terminal_command", map[string]any{"command": "(cd .. && pwd)"}, map[string]any{"type": "Bash", "current_dir": g.collected, "exit_code": 0, "output": "x"}, "").
		tool("call-2", "run_terminal_command", map[string]any{"command": "ls * " + filepath.Base(g.excluded)}, map[string]any{"type": "Bash", "current_dir": g.collected, "exit_code": 0, "output": "x"}, "").
		done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessA, nil, l.out...)
	if !strings.Contains(sentText(g.mustUpload(sessA)), "LATER") {
		t.Error("a subshell cd in one call changed how a later call was judged")
	}
}

func TestGrokHistoryChildWorkspaceChecks(t *testing.T) {
	g := newGrokRig(t)
	other := hookruntest.InitRepo(t)
	g.pol.Repositories = append(g.pol.Repositories, hookruntest.Admitting(other).Repositories...)
	spawn := func(parent, child string, input map[string]any) []string {
		return g.lines(parent).user("FIRST", 0).
			tool("call-s", toolSpawnSubagent, input, map[string]any{"type": "SubagentCompleted", "subagent_id": child, "output": "CHILD-SAW"}, "").
			done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1)).out
	}
	pdir := g.session(g.collected, sessA, nil, spawn(sessA, sessB, map[string]any{"prompt": "go", "cwd": "../" + filepath.Base(other)})...)
	g.meta(pdir, sessA, sessB, nil)
	g.session(other, sessB, map[string]any{"session_kind": "subagent", "git_remotes": []string{g.remote(other)}}, g.lines(sessB).user("go", 0).done(prompt3, usage("m", 1, 1, 1)).out...)
	recs := g.mustUpload(sessA)
	if !strings.Contains(sentText(recs), "LATER") || len(named(recs, semconv.TermaSubagentCallEvent)) != 1 {
		t.Error("a same-team child named by a relative ../ folder was not trusted")
	}

	pdir = g.session(g.collected, sessE, nil, spawn(sessE, sessB, map[string]any{"prompt": "go", "cwd": "~other/x"})...)
	g.meta(pdir, sessE, sessB, nil)
	if recs := g.mustUpload(sessE); strings.Contains(sentText(recs), "LATER") {
		t.Error("a child launched in an unresolvable folder was trusted")
	}

	g.pol.Mode = config.ModeGlobal
	pdir = g.session(g.collected, sessC, nil, spawn(sessC, sessD, map[string]any{"prompt": "go"})...)
	g.meta(pdir, sessC, sessD, nil)
	g.session(g.none, sessD, map[string]any{"session_kind": "subagent", "git_remotes": []string{"https://github.com/other-org/b.git"}},
		g.lines(sessD).user("go", 0).done(prompt3, usage("m", 1, 1, 1)).out...)
	recs = g.mustUpload(sessC)
	if strings.Contains(sentText(recs), "LATER") || len(named(recs, semconv.TermaSubagentCallEvent)) != 0 {
		t.Error("a child whose recorded checkout lost its origin was trusted on a global team")
	}
}

func TestGrokHistoryStringPatternsAreNotGlobs(t *testing.T) {
	g := newGrokRig(t)
	if err := os.Symlink(g.excluded, filepath.Join(g.collected, "zz")); err != nil {
		t.Fatal(err)
	}
	l := g.lines(sessA).user("FIRST", 0).
		tool("call-1", "run_terminal_command", map[string]any{"command": `f=a/b; echo "${f##*/}" "${f%/*}" "${f//*\/x/y}" "${f#/api/v1}"; if [[ "$f" == /* || "$f" == */* ]]; then echo abs; fi`}, map[string]any{"type": "Text", "text": "TOOL-OUTPUT"}, "").
		done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessA, nil, l.out...)
	if text := sentText(g.mustUpload(sessA)); !strings.Contains(text, "LATER") || !strings.Contains(text, "TOOL-OUTPUT") {
		t.Error("a string pattern in a parameter expansion was globbed")
	}
}

func TestGrokHistoryCdDashAcrossCalls(t *testing.T) {
	g := newGrokRig(t)
	sibling := filepath.Base(g.excluded)
	bash := func(dir string) map[string]any {
		return map[string]any{"type": "Bash", "current_dir": dir, "exit_code": 0, "output": "x"}
	}
	l := g.lines(sessA).user("FIRST", 0).
		tool("call-1", "run_terminal_command", map[string]any{"command": "cd .. && cd " + g.collected}, bash(g.collected), "").
		tool("call-3", "run_terminal_command", map[string]any{"command": "cd - && cat " + sibling + "/file.txt && cd " + g.collected}, bash(g.collected), "").
		done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessA, nil, l.out...)
	if strings.Contains(sentText(g.mustUpload(sessA)), "LATER") {
		t.Error("cd - to a folder from an earlier call read another team's checkout unnoticed")
	}
}

func TestGrokHistoryDeepLoopsKeepContent(t *testing.T) {
	g := newGrokRig(t)
	deep := filepath.Join(g.collected, "a", "b", "c", "d", "e", "f", "g", "h", "i")
	hookruntest.WriteFile(t, deep, "sub/x.go", "x")
	for _, command := range []string{
		"for d in */; do cd \"$d\"; git status; cd ..; done; cat sub/x.go",
		"while [ ! -f go.mod ]; do cd ..; done; cd " + deep + " && cat sub/x.go",
	} {
		l := g.lines(sessA).user("FIRST", 0).
			tool("call-1", "run_terminal_command", map[string]any{"command": command}, map[string]any{"type": "Text", "text": "TOOL-OUTPUT"}, "").
			done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
		g.session(deep, sessA, map[string]any{"git_root_dir": g.collected, "git_remotes": []string{g.remote(g.collected)}}, l.out...)
		if !strings.Contains(sentText(g.mustUpload(sessA)), "LATER") {
			t.Errorf("a loop in a deep folder switched the session to metadata only: %s", command)
		}
	}
}

func TestGrokHistoryQuotedPathspecIsNotExpanded(t *testing.T) {
	g := newGrokRig(t)
	hookruntest.WriteFile(t, g.collected, "app/main.go", "x")
	if err := os.Symlink(g.excluded, filepath.Join(g.collected, "ext")); err != nil {
		t.Fatal(err)
	}
	l := g.lines(sessA).user("FIRST", 0).
		tool("call-1", "run_terminal_command", map[string]any{"command": "git -C app ls-files -- '*'"}, map[string]any{"type": "Text", "text": "TOOL-OUTPUT"}, "").
		done(prompt1, usage("m", 1, 1, 1)).user("LATER", 0).done(prompt2, usage("m", 1, 1, 1))
	g.session(g.collected, sessA, nil, l.out...)
	if text := sentText(g.mustUpload(sessA)); !strings.Contains(text, "LATER") || !strings.Contains(text, "TOOL-OUTPUT") {
		t.Error("a quoted git pathspec was expanded in the shell's folder")
	}
}
