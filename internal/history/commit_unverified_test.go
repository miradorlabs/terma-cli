package history

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func sampleCommit(t *testing.T, root, label string) (string, string) {
	t.Helper()
	hookruntest.WriteFile(t, root, "note.txt", label+"\n")
	commitGit(t, root, "add", "note.txt")
	out := commitGit(t, root, "-c", "user.name=Sample", "-c", "user.email=sample@example.test", "commit", "-m", label)
	return out, commitGit(t, root, "rev-parse", "HEAD")
}

func creditedCommits(t *testing.T, rows []confRec) []string {
	t.Helper()
	var shas []string
	for _, r := range rows {
		if confEventName(r.log) == semconv.TermaCommitEvent {
			sha, _ := confAttr(r.attrs, semconv.VCSRefHeadRevisionKey)
			shas = append(shas, sha)
		}
	}
	return shas
}

func TestHistoryCommitFromOtherFolder(t *testing.T) {
	for _, tc := range []struct{ name, policy, from, form, target string }{
		{"only-a", "only-a", "b", "-C", "a"}, {"separate", "separate", "b", "-C", "a"},
		{"parent", "global", "parent", "-C", "a"}, {"parent-cd", "global", "parent", "cd", "a"},
		{"parent-b", "global", "parent", "-C", "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := codexRoutingEnv(t)
			st := twoOrgState(e.now, true)
			switch tc.policy {
			case "only-a":
				st.Projects = st.Projects[:1]
			case "separate":
				st.Projects = st.Projects[:2]
			default:
				st.Projects = st.Projects[2:]
			}
			for i := range st.Projects {
				st.Projects[i].Policy.GitHooks = true
			}
			from, target := map[string]string{"b": e.repoB, "parent": filepath.Dir(e.repoA)}[tc.from], map[string]string{"a": e.repoA, "b": e.repoB}[tc.target]
			id := confUUID("codex", "other-folder-"+tc.name, 1)
			roll := newCodexConfRollout(e).meta(id, e.repoA, nil).turn("t1", e.repoA).user("Edit A")
			roll.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "t1", "item": map[string]any{"type": "FileChange", "id": "edit", "status": "completed", "cwd": e.repoA, "changes": map[string]any{filepath.Join(e.repoA, "note.txt"): map[string]string{"type": "update"}}}})
			roll.done("t1")
			out, _ := sampleCommit(t, target, "elsewhere")
			cmd := "git -C " + target + " commit -m elsewhere"
			if tc.form == "cd" {
				cmd = "cd " + target + " && git commit -m elsewhere"
			}
			args, _ := json.Marshal(map[string]string{"cmd": cmd})
			roll.turn("t2", from).user("Commit")
			roll.add("response_item", map[string]any{"type": "function_call", "name": "exec_command", "call_id": "c1", "arguments": string(args)})
			roll.result("c1", "Process exited with code 0\nOutput:\n"+out).done("t2")
			out, later := sampleCommit(t, e.repoA, "later")
			roll.turn("t3", e.repoA).call("c2", "exec_command", "git commit -m later")
			roll.result("c2", "Process exited with code 0\nOutput:\n"+out).done("t3").write(e, id)
			got := creditedCommits(t, e.upload(st, []string{"codex"}).records())
			if tc.target == "b" && (len(got) != 1 || got[0] != later) || tc.target == "a" && len(got) != 0 {
				t.Fatalf("credited %v, later %s", got, later)
			}
		})
	}
}

func TestHistoryCommitClaudeUnverified(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if src.SourceSystem() != "claude" {
			continue
		}
		for _, mode := range []string{"parent", "cwd-change", "subagent-commit", "subagent-quiet"} {
			t.Run(mode, func(t *testing.T) {
				e := newConfEnv(t, src, conformanceDrivers()["claude"])
				st := twoOrgState(e.now, true)
				st.Projects = st.Projects[2:]
				st.Projects[0].Policy.GitHooks = true
				id := confUUID("claude", "unverified-"+mode, 1)
				if mode == "subagent-quiet" {
					t.Setenv("GIT_COMMITTER_DATE", "2026-11-27T09:00:00Z")
				}
				hidden, _ := sampleCommit(t, e.repoA, "hidden")
				out, later := sampleCommit(t, e.repoA, "later")
				write := []any{map[string]any{"type": "tool_use", "id": "edit", "name": "Write", "input": map[string]any{"file_path": filepath.Join(e.repoA, "note.txt"), "content": "hidden\n"}}}
				lines := []any{
					claudeConfUser(id, e.repoA, "2026-11-27T10:00:00Z", "Edit"),
					claudeConfAssistant(id, e.repoA, "2026-11-27T10:00:01Z", "r0", "tool_use", 5, write),
					claudeConfUser(id, e.repoA, "2026-11-27T10:00:02Z", claudeConfResult("edit", "Done")),
				}
				cwd, after, cmd := e.repoA, e.repoA, "git commit -m hidden"
				switch mode {
				case "parent":
					cwd, after, cmd = filepath.Dir(e.repoA), filepath.Dir(e.repoA), "git -C "+e.repoA+" commit -m hidden"
				case "cwd-change":
					cmd, after = "git commit -m hidden && cd "+e.repoB, e.repoB
				}
				if mode == "parent" || mode == "cwd-change" {
					lines = append(lines,
						claudeConfAssistant(id, cwd, "2026-11-27T10:00:03Z", "r1", "tool_use", 5, claudeConfToolUse("c1", cmd)),
						claudeConfUser(id, after, "2026-11-27T10:00:04Z", claudeConfResult("c1", hidden), claudeConfLine{"toolUseResult": map[string]any{"stdout": hidden}}))
				} else {
					task := []any{map[string]any{"type": "tool_use", "id": "task", "name": "Agent", "input": map[string]any{"description": "Commit", "prompt": "Commit the note", "subagent_type": "general-purpose"}}}
					lines = append(lines,
						claudeConfAssistant(id, e.repoA, "2026-11-27T10:00:03Z", "r1", "tool_use", 5, task),
						claudeConfUser(id, e.repoA, "2026-11-27T10:00:04Z", claudeConfResult("task", "Done"), claudeConfLine{"toolUseResult": map[string]any{"status": "completed", "agentId": "a1"}}))
					sub := "git status"
					if mode == "subagent-commit" {
						sub = cmd
					}
					e.write(filepath.Join(claudeConfPath(e, "claude", id), "subagents", "agent-a1.jsonl"), confLines(
						claudeConfAssistant(id, e.repoA, "2026-11-27T10:00:03.200Z", "s1", "tool_use", 5, claudeConfToolUse("s1", sub), claudeConfLine{"isSidechain": true, "agentId": "a1"}),
						claudeConfUser(id, e.repoA, "2026-11-27T10:00:03.400Z", claudeConfResult("s1", hidden), claudeConfLine{"isSidechain": true, "agentId": "a1", "toolUseResult": map[string]any{"stdout": hidden}})))
				}
				e.write(claudeConfPath(e, "claude", id)+".jsonl", confLines(append(lines,
					claudeConfAssistant(id, e.repoA, "2026-11-27T10:00:05Z", "r2", "tool_use", 5, claudeConfToolUse("c2", "git commit -m later")),
					claudeConfUser(id, e.repoA, "2026-11-27T10:00:06Z", claudeConfResult("c2", out), claudeConfLine{"toolUseResult": map[string]any{"stdout": out}}),
					claudeConfAssistant(id, e.repoA, "2026-11-27T10:00:07Z", "r3", "end_turn", 5, claudeConfText("Done")))...))
				capture := newConfCapture(t)
				opts := uploadOpts(e.stateDir, st, capture.srv, e.now, src)
				opts.ConsentFor, opts.Filter = selectedAgents("claude"), confFilter()
				if _, err := Upload(t.Context(), opts); err != nil {
					t.Fatal(err)
				}
				got := creditedCommits(t, capture.records())
				if mode == "subagent-quiet" && (len(got) != 1 || got[0] != later) || mode != "subagent-quiet" && len(got) != 0 {
					t.Fatalf("credited %v, later %s", got, later)
				}
			})
		}
	}
}

func TestHistoryCommitLimitStillForgets(t *testing.T) {
	root := hookruntest.InitRepo(t)
	target := commitTarget(t, root)
	hookruntest.WriteFile(t, root, "file", "bird\n")
	commitGit(t, root, "add", "file")
	out := commitGit(t, root, "commit", "-m", "flock")
	b := commitSession{timedOut: &sync.Map{}, attempts: maxCommitLookups - 1}
	seg := agents.HistorySegment{SessionID: "s", Cwd: root, Git: []agents.HistoryGit{{Tool: "codex", At: time.Now(), Edits: []string{"file", "other"}}, {Tool: "codex", Command: "git commit", Output: out, At: time.Now()}}}
	b.enrich(t.Context(), &seg, target, time.Time{})
	if b.attempts != maxCommitLookups || b.pending != 1 {
		t.Fatalf("attempts %d pending %d", b.attempts, b.pending)
	}
	seg = agents.HistorySegment{SessionID: "s", Cwd: root, Git: []agents.HistoryGit{{Tool: "codex", Command: "git commit -m hidden", At: time.Now()}}}
	b.enrich(t.Context(), &seg, target, time.Time{})
	if b.pending != 0 || len(b.edits) != 0 {
		t.Fatalf("unverifiable commit after the lookup cap left %d edits", b.pending)
	}
}
