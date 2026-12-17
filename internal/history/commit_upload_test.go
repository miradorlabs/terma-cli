package history

import (
	"encoding/json"
	"fmt"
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
		cases := []string{"on", "off", "no-content"}
		if name == "codex" {
			cases = append(cases, "response")
		}
		for _, mode := range cases {
			t.Run(name+"-"+mode, func(t *testing.T) {
				e := newConfEnv(t, src, conformanceDrivers()[name])
				root := e.repoA
				id := confUUID(name, "commit", 1)
				commitGit(t, root, "symbolic-ref", "HEAD", "refs/heads/main")
				hookruntest.WriteFile(t, root, "note.txt", "Gold\n")
				commitGit(t, root, "add", "note.txt")
				output := commitGit(t, root, "-c", "user.name=Sample", "-c", "user.email=sample@example.test", "commit", "-m", "Gold wren")
				sha := commitGit(t, root, "rev-parse", "HEAD")
				commitGit(t, root, "switch", "-c", "later")
				cmd := "git add note.txt && git commit -m 'Gold wren'"
				if name == "claude" {
					e.write(claudeConfPath(e, name, id)+".jsonl", confLines(
						claudeConfUser(id, root, "2026-11-27T10:00:00Z", "Make a commit"),
						claudeConfAssistant(id, root, "2026-11-27T10:00:01Z", "r1", "tool_use", 11, claudeConfToolUse("tu", cmd)),
						claudeConfUser(id, root, "2026-11-27T10:00:02Z", claudeConfResult("tu", output), claudeConfLine{"toolUseResult": map[string]any{"stdout": output}}),
						claudeConfAssistant(id, root, "2026-11-27T10:00:03Z", "r2", "end_turn", 23, claudeConfText("Done"))))
				} else {
					r := newCodexConfRollout(e).meta(id, root, nil).turn("turn", root).user("Make a commit")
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
						for _, test := range []struct {
							id, cwd, status string
							exit            int
						}{{"ok", root, "completed", 0}, {"failed", root, "failed", 7}, {"elsewhere", e.repoB, "completed", 0}} {
							r.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "turn", "item": map[string]any{"id": test.id, "type": "CommandExecution", "status": test.status, "exit_code": test.exit, "source": "unified_exec_startup", "cwd": test.cwd, "command": []string{"/bin/bash", "-lc", cmd}, "aggregated_output": output}})
						}
					}
					r.reply("Done").done("turn").write(e, id)
				}
				srv, received := captureServer(t)
				st := twoOrgState(e.now, false)
				st.Projects[0].Policy.GitHooks = mode != "off"
				st.Projects[0].Policy.IncludeToolContent = mode != "no-content"
				opts := uploadOpts(e.stateDir, st, srv, e.now, src)
				opts.ConsentFor, opts.Filter = selectedAgents(name), confFilter()
				sum, err := Upload(t.Context(), opts)
				if err != nil || sum.SentSessions != 1 {
					t.Fatalf("upload %+v err=%v", sum, err)
				}
				got := received()["project-a"]
				if mode == "no-content" {
					checkSent(t, got, []string{sha, semconv.TermaCommitFileStatsKey}, []string{"git_commit_id", semconv.TermaRepositoryRootKey})
					return
				}
				checkSent(t, got, []string{"Gold wren", sha[:7]}, nil)
				if mode == "off" {
					checkSent(t, got, nil, []string{sha, semconv.TermaCommitFileStatsKey, "git_commit_id"})
					return
				}
				checkSent(t, got, []string{sha, semconv.TermaCommitFileStatsKey, "note.txt"}, nil)
				if strings.Count(got, semconv.TermaCommitFileStatsReportedKey) != 1 || strings.Contains(got, "git_commit_id") != (name == "claude") {
					t.Errorf("wrong commit record count or structured result ID")
				}
			})
		}
	}
}
