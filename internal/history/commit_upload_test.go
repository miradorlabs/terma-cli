package history

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func commitGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := gitx.Git(t.Context(), root, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHistoryCommitUpload(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		name := src.SourceSystem()
		if name != "claude" && name != "codex" {
			continue
		}
		cases := []string{"on", "off", "no-content", "human", "wrong-file", "changed-origin", "all", "attached", "quoted", "same-checkout", "symlink", "parallel"}
		if name == "claude" {
			cases = append(cases, "config-edit", "heredoc", "add-heredoc")
		}
		if name == "codex" {
			cases = append(cases, "response")
		}
		for _, mode := range cases {
			t.Run(name+"-"+mode, func(t *testing.T) {
				e := newConfEnv(t, src, conformanceDrivers()[name])
				root := e.repoA
				if mode == "symlink" {
					root = filepath.Join(t.TempDir(), "alias")
					if err := os.Symlink(e.repoA, root); err != nil {
						t.Skip(err)
					}
				}
				id := confUUID(name, "commit", 1)
				commitGit(t, root, "symbolic-ref", "HEAD", "refs/heads/main")
				hookruntest.WriteFile(t, root, "note.txt", "Gold\n")
				commitGit(t, root, "add", "note.txt")
				message := "Gold wren"
				if strings.HasSuffix(mode, "heredoc") {
					message += "\n\nA second paragraph.\n\nTest-Trailer: Finch"
				}
				output := commitGit(t, root, "-c", "user.name=Sample", "-c", "user.email=sample@example.test", "commit", "-m", message)
				sha := commitGit(t, root, "rev-parse", "HEAD")
				commitGit(t, root, "switch", "-c", "later")
				cmd := "git add note.txt && git commit -m 'Gold wren'"
				edited := filepath.Join(root, "note.txt")
				switch mode {
				case "human":
					edited = ""
				case "wrong-file":
					edited = filepath.Join(root, "manual.txt")
				case "changed-origin":
					commitGit(t, root, "remote", "set-url", "origin", confRemoteB)
				case "config-edit":
					commitGit(t, root, "config", "user.name", "New name")
					if err := os.Chtimes(filepath.Join(root, ".git", "config"), e.now, e.now); err != nil {
						t.Fatal(err)
					}
				case "quoted":
					cmd = "git -C \"" + root + "\" commit -m 'Gold wren'"
				case "attached":
					cmd = "git commit -am'Gold wren'"
				case "same-checkout":
					cmd = "git -C " + root + " commit -m 'Gold wren'"
				case "all":
					cmd = "git commit -am 'Gold wren'"
				case "heredoc", "add-heredoc":
					cmd = "git commit -m \"$(cat <<'EOF'\n" + message + "\nEOF\n)\""
					if mode == "add-heredoc" {
						cmd = "git add note.txt && " + cmd
					}
				}
				if name == "claude" {
					tool := []any{map[string]any{"type": "tool_use", "id": "edit", "name": "Write", "input": map[string]any{"file_path": edited, "content": "Gold\n"}}}
					if edited == "" {
						tool = claudeConfToolUse("edit", "echo ready")
					}
					lines := []any{
						claudeConfUser(id, root, "2026-11-27T10:00:00Z", "Make a commit"),
						claudeConfAssistant(id, root, "2026-11-27T10:00:00.100Z", "before", "tool_use", 5, tool),
						claudeConfUser(id, root, "2026-11-27T10:00:00.200Z", claudeConfResult("edit", "Done")),
						claudeConfAssistant(id, root, "2026-11-27T10:00:01Z", "r1", "tool_use", 11, claudeConfToolUse("tu", cmd)),
					}
					if mode == "parallel" {
						lines[3] = claudeConfAssistant(id, root, "2026-11-27T10:00:01Z", "r1", "tool_use", 11, append(claudeConfToolUse("tu", cmd), claudeConfToolUse("other", "ls")...))
						lines = append(lines, claudeConfUser(id, root, "2026-11-27T10:00:01.500Z", claudeConfResult("other", "note.txt")))
					}
					e.write(claudeConfPath(e, name, id)+".jsonl", confLines(append(lines,
						claudeConfUser(id, root, "2026-11-27T10:00:02Z", claudeConfResult("tu", output), claudeConfLine{"toolUseResult": map[string]any{"stdout": output}}),
						claudeConfAssistant(id, root, "2026-11-27T10:00:03Z", "r2", "end_turn", 23, claudeConfText("Done")))...))
				} else {
					r := newCodexConfRollout(e)
					if mode == "changed-origin" {
						r.add("session_meta", map[string]any{"id": id, "cwd": root, "git": map[string]string{"repository_url": confRemoteA}})
					} else {
						r.meta(id, root, nil)
					}
					r.turn("turn", root).user("Make a commit")
					if edited != "" {
						r.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "turn", "item": map[string]any{"type": "FileChange", "status": "completed", "id": "edit", "changes": map[string]any{edited: map[string]any{"type": "add"}}}})
					}
					if mode == "response" {
						for _, test := range []struct {
							id, cwd string
							exit    int
						}{
							{"ok", ".", 0}, {"failed", ".", 7}, {"elsewhere", e.repoB, 0}, {"ambiguous", "link/..", 0},
						} {
							args, _ := json.Marshal(map[string]string{"cmd": cmd, "workdir": test.cwd})
							r.add("response_item", map[string]any{"type": "function_call", "name": "exec_command", "arguments": string(args), "call_id": test.id}).
								result(test.id, fmt.Sprintf("Wall time: 0.004 seconds\nProcess exited with code %d\nOutput:\n%s", test.exit, output))
						}
					} else {
						if mode == "parallel" {
							r.call("other", "exec_command", "ls")
						}
						for _, test := range []struct {
							id, cwd, status string
							exit            int
						}{{"ok", root, "completed", 0}, {"failed", root, "failed", 7}, {"elsewhere", e.repoB, "completed", 0}} {
							r.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "turn", "item": map[string]any{"id": test.id, "type": "CommandExecution", "status": test.status, "exit_code": test.exit, "source": "unified_exec_startup", "cwd": test.cwd, "command": []string{"/bin/bash", "-lc", cmd}, "aggregated_output": output}})
						}
						if mode == "parallel" {
							r.result("other", "Process exited with code 0\nOutput:\nnote.txt")
						}
					}
					r.reply("Done").done("turn").write(e, id)
				}
				capture := newConfCapture(t)
				st := twoOrgState(e.now, false)
				if mode == "changed-origin" {
					st.Projects = st.Projects[:1]
					st.Projects[0].Policy.Repositories = append(st.Projects[0].Policy.Repositories, "github.com/org-b/secret")
				}
				st.Projects[0].Policy.GitHooks = mode != "off"
				st.Projects[0].Policy.IncludeToolContent = mode != "no-content"
				opts := uploadOpts(e.stateDir, st, capture.srv, e.now, src)
				opts.ConsentFor, opts.Filter = selectedAgents(name), confFilter()
				sum, err := Upload(t.Context(), opts)
				if name == "codex" && mode == "changed-origin" {
					rows := capture.records()
					if err != nil || sum.SentSessions != 1 || len(rows) != 1 {
						t.Fatalf("expected only the independent checkout result: %+v err=%v", sum, err)
					}
					if call, _ := confAttr(rows[0].attrs, "call_id"); call != "elsewhere" || confEventName(rows[0].log) != "codex.tool_result" {
						t.Fatalf("uploaded despite recorded origin mismatch: %v", rows[0].log)
					}
					return
				}
				want := 1
				if name == "codex" && mode != "response" {
					want++
					checkSent(t, capture.raw("project-b"), []string{"elsewhere", "Gold wren"}, []string{sha, semconv.TermaCommitFileStatsKey})
				}
				if err != nil || sum.SentSessions != want {
					t.Fatalf("upload %+v err=%v", sum, err)
				}
				got := capture.raw("project-a")
				if mode == "no-content" {
					checkSent(t, got, []string{sha, semconv.TermaCommitFileStatsKey}, []string{"git_commit_id", semconv.TermaRepositoryRootKey})
					return
				}
				checkSent(t, got, []string{"Gold wren", sha[:7]}, nil)
				if mode == "off" || mode == "human" || mode == "wrong-file" {
					checkSent(t, got, nil, []string{sha, semconv.TermaCommitFileStatsKey, "git_commit_id"})
					return
				}
				checkSent(t, got, []string{sha, semconv.TermaCommitFileStatsKey, "note.txt"}, nil)
				if mode == "changed-origin" {
					var remote string
					for _, rec := range capture.records() {
						if rec.log.GetEventName() == semconv.TermaCommitEvent {
							remote, _ = confAttr(rec.attrs, semconv.VCSRepositoryURLFullKey)
						}
					}
					if remote != gitx.NormalizeRemote(confRemoteB) {
						t.Fatalf("commit routed to %q, want current remote %q", remote, confRemoteB)
					}
				}
				if mode == "all" || mode == "attached" {
					checkSent(t, got, []string{semconv.TermaFilesTouchedEvent, semconv.TermaCheckoutIDKey}, nil)
					for _, rec := range capture.records() {
						switch rec.log.GetEventName() {
						case semconv.TermaCommitEvent:
							if branch, _ := confAttr(rec.attrs, semconv.VCSRefHeadNameKey); branch != "main" {
								t.Errorf("wrong branch %q", branch)
							}
							for _, key := range []string{semconv.VCSRefHeadNameKey, semconv.VCSRefHeadTypeKey, semconv.TermaRepositoryWorktreeLinkedKey} {
								if value, found := confAttr(rec.res, key); found {
									t.Errorf("commit resource has %s=%s", key, value)
								}
							}
						case semconv.TermaFilesTouchedEvent:
							if _, ok := confAttr(rec.res, semconv.TermaRepositoryWorktreeLinkedKey); !ok {
								t.Error("touch lost worktree flag")
							}
						}
					}
				}
				if strings.Count(got, semconv.TermaCommitFileStatsReportedKey) != 1 || strings.Contains(got, "git_commit_id") != (name == "claude") {
					t.Errorf("wrong commit record count or structured result ID")
				}
			})
		}
	}
}
