package history

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

const noUpstream = "\nfatal: The current branch main has no upstream branch."

func datedGit(t *testing.T, root, when string, args ...string) string {
	t.Helper()
	t.Setenv("GIT_COMMITTER_DATE", when)
	return commitGit(t, root, append([]string{"-c", "user.name=Sample", "-c", "user.email=sample@example.test"}, args...)...)
}

func committedFirst(mode string) []string {
	return map[string][]string{"m": {"first"}, "am": {"first"}, "response": {"first"}, "hook": {"fixed"}}[mode]
}

func TestHistoryCommitCodexRepositoryCheck(t *testing.T) {
	for _, mode := range []string{"m", "am", "response", "script", "hook", "unverified"} {
		t.Run(mode, func(t *testing.T) {
			e := codexRoutingEnv(t)
			st := twoOrgState(e.now, true)
			st.Projects = st.Projects[2:]
			st.Projects[0].Policy.GitHooks = true
			roll := newCodexConfRollout(e)
			hookruntest.WriteFile(t, e.repoA, "note.txt", "seed\n")
			datedGit(t, e.repoA, roll.at.Add(-time.Hour).Format(time.RFC3339), "add", "note.txt")
			datedGit(t, e.repoA, roll.at.Add(-time.Hour).Format(time.RFC3339), "commit", "-qm", "seed")
			id := confUUID("codex", "repository-check-"+mode, 1)
			roll.meta(id, e.repoA, nil).turn("turn", e.repoA).user("Commit the note")
			item := func(v map[string]any) {
				roll.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "turn", "item": v})
			}
			edit := func(tag string) {
				item(map[string]any{"type": "FileChange", "id": tag, "status": "completed", "cwd": e.repoA, "changes": map[string]any{filepath.Join(e.repoA, "note.txt"): map[string]string{"type": "update"}}})
			}
			run := func(tag, cmd string, exit int, out string) {
				if mode == "response" {
					roll.call(tag, "exec_command", cmd).result(tag, fmt.Sprintf("Process exited with code %d\nOutput:\n%s", exit, out))
					return
				}
				roll.add("response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "w-" + tag, "input": "run()"})
				status := map[bool]string{true: "completed", false: "failed"}[exit == 0]
				item(map[string]any{"type": "CommandExecution", "id": tag, "status": status, "cwd": e.repoA, "command": []string{"/bin/bash", "-lc", cmd}, "exit_code": exit, "aggregated_output": out})
				roll.add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "w-" + tag, "output": "done"})
			}
			commit := func(label string, args ...string) string {
				hookruntest.WriteFile(t, e.repoA, "note.txt", label+"\n")
				commitGit(t, e.repoA, "add", "note.txt")
				return datedGit(t, e.repoA, roll.at.Format(time.RFC3339), append([]string{"commit"}, args...)...)
			}
			edit("edit")
			shas := map[string]string{}
			switch mode {
			case "m", "am", "response":
				args := []string{"-am", "first"}
				if mode != "am" {
					args = []string{"-m", "first"}
				}
				out := commit("first", args...)
				run("first", "git commit "+args[0]+" first && git push", 128, out+noUpstream)
			case "script":
				out := commit("scripted", "-am", "scripted")
				run("script", "sh commit.sh", 0, out)
			case "hook":
				run("first", "git commit -am first", 1, "pre-commit: BAD is not allowed in note.txt\n")
				edit("again")
				run("fixed", "git commit -am fixed", 0, commit("fixed", "-am", "fixed"))
			case "unverified":
				run("first", "git commit -m first && git push", 128, "[main 1234567] first\n 1 file changed, 1 insertion(+), 1 deletion(-)"+noUpstream)
			}
			if mode != "hook" {
				run("second", "git commit -am second", 0, commit("second", "-am", "second"))
			}
			for _, label := range []string{"first", "fixed"} {
				if sha, err := exec.Command("git", "-C", e.repoA, "log", "-1", "--format=%H", "--grep=^"+label+"$").Output(); err == nil && len(sha) > 0 {
					shas[label] = string(sha[:40])
				}
			}
			roll.done("turn").write(e, id)
			got := creditedCommits(t, e.upload(st, []string{"codex"}).records())
			var want []string
			for _, label := range committedFirst(mode) {
				want = append(want, shas[label])
			}
			if !slices.Equal(got, want) {
				t.Fatalf("credited %v, want %v", got, want)
			}
		})
	}
}

func TestHistoryCommitClaudeRepositoryCheck(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if src.SourceSystem() != "claude" {
			continue
		}
		for _, mode := range []string{"m", "am", "script", "hook", "unverified", "async", "subagent-order"} {
			t.Run(mode, func(t *testing.T) {
				e := newConfEnv(t, src, conformanceDrivers()["claude"])
				st := twoOrgState(e.now, true)
				st.Projects = st.Projects[2:]
				st.Projects[0].Policy.GitHooks = true
				id := confUUID("claude", "repository-check-"+mode, 1)
				at := func(s int) string { return time.Date(2026, 11, 27, 10, 0, s, 0, time.UTC).Format(time.RFC3339) }
				hookruntest.WriteFile(t, e.repoA, "note.txt", "seed\n")
				datedGit(t, e.repoA, at(0), "add", "note.txt")
				datedGit(t, e.repoA, "2026-11-27T09:00:00Z", "commit", "-qm", "seed")
				commit := func(s int, label string, args ...string) string {
					hookruntest.WriteFile(t, e.repoA, "note.txt", label+"\n")
					commitGit(t, e.repoA, "add", "note.txt")
					return datedGit(t, e.repoA, at(s), append([]string{"commit"}, args...)...)
				}
				write := func(tag string) []any {
					return []any{map[string]any{"type": "tool_use", "id": tag, "name": "Write", "input": map[string]any{"file_path": filepath.Join(e.repoA, "note.txt"), "content": tag + "\n"}}}
				}
				bash := func(s int, tag, cmd, out string, failed bool, extra ...claudeConfLine) []any {
					result := []any{map[string]any{"type": "tool_result", "tool_use_id": tag, "content": out, "is_error": failed}}
					return []any{
						claudeConfAssistant(id, e.repoA, at(s), "r"+tag, "tool_use", 5, claudeConfToolUse(tag, cmd), extra...),
						claudeConfUser(id, e.repoA, at(s+1), result, append(extra, claudeConfLine{"toolUseResult": map[string]any{"stdout": out}})...),
					}
				}
				lines := []any{
					claudeConfUser(id, e.repoA, at(1), "Commit the note"),
					claudeConfAssistant(id, e.repoA, at(2), "r0", "tool_use", 5, write("edit")),
					claudeConfUser(id, e.repoA, at(3), claudeConfResult("edit", "Done")),
				}
				var want []string
				switch mode {
				case "m", "am":
					args := []string{"-am", "first"}
					if mode == "m" {
						args = []string{"-m", "first"}
					}
					out := commit(10, "first", args...)
					want = append(want, commitGit(t, e.repoA, "rev-parse", "HEAD"))
					lines = append(lines, bash(10, "first", "git commit "+args[0]+" first && git push", "Exit code 128\n"+out+noUpstream, true)...)
				case "script":
					lines = append(lines, bash(10, "script", "sh commit.sh", commit(10, "scripted", "-am", "scripted"), false)...)
				case "hook":
					lines = append(lines, bash(10, "first", "git commit -am first", "Exit code 1\npre-commit: BAD is not allowed in note.txt", true)...)
					lines = append(lines, claudeConfAssistant(id, e.repoA, at(12), "r1", "tool_use", 5, write("again")), claudeConfUser(id, e.repoA, at(13), claudeConfResult("again", "Done")))
					lines = append(lines, bash(20, "fixed", "git commit -am fixed", commit(20, "fixed", "-am", "fixed"), false)...)
					want = append(want, commitGit(t, e.repoA, "rev-parse", "HEAD"))
				case "unverified":
					lines = append(lines, bash(10, "first", "git commit -m first && git push", "Exit code 128\n[main 1234567] first\n 1 file changed, 1 insertion(+), 1 deletion(-)"+noUpstream, true)...)
				case "async", "subagent-order":
					task := []any{map[string]any{"type": "tool_use", "id": "task", "name": "Agent", "input": map[string]any{"description": "Commit", "prompt": "Commit the note", "subagent_type": "general-purpose"}}}
					lines = append(lines,
						claudeConfAssistant(id, e.repoA, at(4), "r1", "tool_use", 5, task),
						claudeConfUser(id, e.repoA, at(5), claudeConfResult("task", "Launched"), claudeConfLine{"toolUseResult": map[string]any{"isAsync": true, "status": "async_launched", "agentId": "a1"}}))
					sidechain := claudeConfLine{"isSidechain": true, "agentId": "a1"}
					if mode == "async" {
						lines = append(lines, claudeConfAssistant(id, e.repoA, at(6), "r2", "tool_use", 5, write("again")), claudeConfUser(id, e.repoA, at(7), claudeConfResult("again", "Done")))
						e.write(filepath.Join(claudeConfPath(e, "claude", id), "subagents", "agent-a1.jsonl"), confLines(bash(11, "sub", "git commit -am sub", commit(11, "sub", "-am", "sub"), false, sidechain)...))
						break
					}
					e.write(filepath.Join(claudeConfPath(e, "claude", id), "subagents", "agent-a1.jsonl"), confLines(claudeConfAssistant(id, e.repoA, at(8), "s0", "tool_use", 5, write("subedit"), sidechain), claudeConfUser(id, e.repoA, at(9), claudeConfResult("subedit", "Done"), sidechain)))
					lines = append(lines, bash(14, "main", "git commit -am main", commit(14, "main", "-am", "main"), false)...)
					want = append(want, commitGit(t, e.repoA, "rev-parse", "HEAD"))
					e.write(filepath.Join(claudeConfPath(e, "claude", id), "subagents", "agent-a2.jsonl"), confLines(bash(31, "later", "git commit -am later", commit(31, "later", "-am", "later"), false, claudeConfLine{"isSidechain": true, "agentId": "a2"})...))
				}
				if mode != "hook" && mode != "subagent-order" {
					lines = append(lines, bash(30, "second", "git commit -am second", commit(30, "second", "-am", "second"), false)...)
				}
				e.write(claudeConfPath(e, "claude", id)+".jsonl", confLines(append(lines, claudeConfAssistant(id, e.repoA, at(40), "r9", "end_turn", 5, claudeConfText("Done")))...))
				capture := newConfCapture(t)
				opts := uploadOpts(e.stateDir, st, capture.srv, e.now, src)
				opts.ConsentFor, opts.Filter = selectedAgents("claude"), confFilter()
				if _, err := Upload(t.Context(), opts); err != nil {
					t.Fatal(err)
				}
				if got := creditedCommits(t, capture.records()); !slices.Equal(got, want) {
					t.Fatalf("credited %v, want %v", got, want)
				}
			})
		}
	}
}

func TestHistoryCommitRepositoryCheckTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip(err)
	}
	root := hookruntest.InitRepo(t)
	target := commitTarget(t, root)
	hookruntest.WriteFile(t, root, "file", "seed\n")
	commitGit(t, root, "add", "file")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	commitGit(t, root, "commit", "-qm", "seed")
	t.Setenv("GIT_COMMITTER_DATE", "")
	hookruntest.WriteFile(t, root, "file", "bird\n")
	out := commitGit(t, root, "commit", "-am", "flock")
	segment := func() agents.HistorySegment {
		return agents.HistorySegment{SessionID: "s", Cwd: root, Git: []agents.HistoryGit{{Tool: "codex", At: time.Now().Add(-time.Minute), Edits: []string{"file"}}, {Tool: "codex", Command: "git commit -am flock", Output: out, At: time.Now()}}}
	}
	control := commitSession{timedOut: &sync.Map{}}
	seg := segment()
	if control.enrich(t.Context(), &seg, target, time.Time{}); seg.SupplementalLogs == nil {
		t.Fatal("control commit not credited")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *--since=*) exec /bin/sleep 10;; esac\nexec " + gitPath + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	b := commitSession{timedOut: &sync.Map{}}
	seg = segment()
	b.enrich(t.Context(), &seg, target, time.Time{})
	if seg.SupplementalLogs != nil || b.pending != 0 {
		t.Fatalf("credited after the repository check timed out, pending %d", b.pending)
	}
}
