package history

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestHistoryCommitInterleavedCheckouts(t *testing.T) {
	for _, tc := range []struct{ policy, edits, order string }{
		{"global", "ab", "ab"}, {"global", "ab", "ba"}, {"global", "a", "ba"}, {"global", "b", "ab"},
		{"separate", "ab", "ab"}, {"only-a", "ab", "ba"},
	} {
		t.Run(tc.policy+"-"+tc.edits+"-"+tc.order, func(t *testing.T) {
			e := codexRoutingEnv(t)
			st := twoOrgState(e.now, true)
			projects := map[byte]string{'a': "project-a", 'b': "project-b"}
			switch tc.policy {
			case "only-a":
				st.Projects = st.Projects[:1]
				delete(projects, 'b')
			case "global":
				st.Projects = st.Projects[2:]
				projects['a'], projects['b'] = "project-p", "project-p"
			case "separate":
				st.Projects = st.Projects[:2]
			}
			for i := range st.Projects {
				st.Projects[i].Policy.GitHooks = true
			}
			roots := map[byte]string{'a': e.repoA, 'b': e.repoB}
			id := confUUID("codex", "commit-locations", 1)
			roll := newCodexConfRollout(e).meta(id, e.repoA, nil).turn("turn", e.repoA).user("Commit changes")
			item := func(v map[string]any) {
				roll.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "turn", "item": v})
			}
			for i := range tc.edits {
				k := tc.edits[i]
				item(map[string]any{"type": "FileChange", "id": "edit-" + string(k), "status": "completed", "cwd": roots[k], "changes": map[string]any{filepath.Join(roots[k], "note.txt"): map[string]string{"type": "add"}}})
			}
			want := map[string]string{}
			results := map[string]string{}
			for i := range tc.order {
				k := tc.order[i]
				root := roots[k]
				label := "Bird-" + string(k)
				hookruntest.WriteFile(t, root, "note.txt", label+"\n")
				commitGit(t, root, "add", "note.txt")
				out := commitGit(t, root, "-c", "user.name=Sample", "-c", "user.email=sample@example.test", "commit", "-m", label)
				call := "commit-" + string(k)
				cmd := "git commit -m " + label
				args, _ := json.Marshal(map[string]string{"cmd": cmd, "workdir": root})
				roll.add("response_item", map[string]any{"type": "function_call", "name": "exec_command", "call_id": call, "arguments": string(args)})
				item(map[string]any{"type": "CommandExecution", "id": call, "status": "completed", "cwd": root, "command": []string{"git", "commit", "-m", label}, "exit_code": 0, "aggregated_output": out})
				roll.result(call, "Process exited with code 0\nOutput:\n"+out)
				if project := projects[k]; project != "" {
					repo := map[byte]string{'a': "app", 'b': "secret"}[k]
					results[call] = project + "/" + repo
					if strings.Contains(tc.edits, string(k)) {
						want[commitGit(t, root, "rev-parse", "HEAD")] = project + "/" + repo
					}
				}
			}
			roll.done("turn").write(e, id)
			for _, r := range e.upload(st, []string{"codex"}).records() {
				switch confEventName(r.log) {
				case "codex.tool_result":
					call, _ := confAttr(r.attrs, "call_id")
					if !strings.HasPrefix(call, "commit-") {
						continue
					}
					repo, _ := confAttr(r.res, semconv.VCSRepositoryNameKey)
					if results[call] != r.project+"/"+repo {
						t.Errorf("unexpected command %q in %s/%s", call, r.project, repo)
					}
					delete(results, call)
				case semconv.TermaCommitEvent:
					sha, _ := confAttr(r.attrs, semconv.VCSRefHeadRevisionKey)
					repo, _ := confAttr(r.attrs, semconv.VCSRepositoryNameKey)
					if want[sha] != r.project+"/"+repo {
						t.Errorf("unexpected commit %s in %s/%s", sha, r.project, repo)
					}
					delete(want, sha)
				}
			}
			if len(want)+len(results) > 0 {
				t.Fatalf("missing commits %v or results %v", want, results)
			}
		})
	}
}

func TestHistoryCommitScanVersion(t *testing.T) {
	r := newCacheRig(t)
	src := codexRoutingEnv(t).src
	file := r.src.files[0]
	file.SourceSystem = "codex"
	file.SessionID = confUUID("codex", "pending-result", 1)
	args, _ := json.Marshal(map[string]string{"cmd": "git commit", "workdir": t.TempDir()})
	body := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q}}
{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"cmd","arguments":%q}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"cmd","output":"Bird"}}
`, file.SessionID, r.repo, string(args))
	writeAged(t, file.Path, body, file.ModTime)
	files := []agents.HistoryFile{file}
	r.scan(src, r.resolver, files)
	s, err := OpenStoreForUpload(r.stateDir, "acc1", "default")
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.db.Exec("UPDATE scan_cache SET parser_version=8, segments_json='[]' WHERE session_id=?", file.SessionID)
	_ = s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("cached %d rows: %v", n, err)
	}
	scans := r.scan(src, r.newResolver(true), files)
	if segs := scans[0].segs; len(segs) != 1 || !segs[0].ok || segs[0].records != 2 {
		t.Fatalf("missing pending result: %s", routedRecords(scans))
	}
}

func TestHistoryCommitSuppressedWrapper(t *testing.T) {
	for _, coverage := range []string{"global", "only-a", "before-start", "other-checkout"} {
		t.Run(coverage, func(t *testing.T) {
			e := codexRoutingEnv(t)
			st := twoOrgState(e.now, true)
			if coverage != "only-a" {
				st.Projects = st.Projects[2:]
			} else {
				st.Projects = st.Projects[:1]
			}
			st.Projects[0].Policy.GitHooks = true
			id := confUUID("codex", "suppressed-commit", 1)
			roll := newCodexConfRollout(e).meta(id, e.repoA, nil).turn("turn", e.repoA).user("Record edits")
			turn, root := "turn", e.repoA
			if coverage == "other-checkout" {
				root = e.repoB
			}
			item := func(v map[string]any) {
				roll.add("event_msg", map[string]any{"type": "item_completed", "turn_id": turn, "item": v})
			}
			edit := func(tag string) {
				item(map[string]any{"type": "FileChange", "id": tag, "status": "completed", "cwd": root, "changes": map[string]any{filepath.Join(root, "note.txt"): map[string]string{"type": "update"}}})
			}
			commit := func(label string) string {
				t.Setenv("GIT_COMMITTER_DATE", roll.at.Format(time.RFC3339))
				hookruntest.WriteFile(t, root, "note.txt", label+"\n")
				commitGit(t, root, "add", "note.txt")
				out := commitGit(t, root, "-c", "user.name=Sample", "-c", "user.email=sample@example.test", "commit", "-m", label)
				item(map[string]any{"type": "CommandExecution", "id": label, "status": "completed", "cwd": root, "command": []string{"git", "commit", "-m", label}, "exit_code": 0, "aggregated_output": out})
				return commitGit(t, root, "rev-parse", "HEAD")
			}
			edit("first")
			if coverage == "before-start" {
				turn = "return"
				roll.done("turn").turn("away", e.repoB).user("Visit B").done("away").turn(turn, e.repoA)
			}
			roll.add("response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "wrapper", "input": "run()"})
			overlap := coverage == "before-start" || coverage == "other-checkout"
			if overlap {
				roll.call("pending", "exec_command", "pwd")
			}
			item(map[string]any{"type": "CommandExecution", "id": "visit", "status": "completed", "cwd": e.repoB, "command": []string{"pwd"}, "exit_code": 0, "aggregated_output": e.repoB})
			hidden := commit("hidden")
			if coverage == "global" {
				item(map[string]any{"type": "CommandExecution", "id": "back", "status": "completed", "cwd": e.repoB, "command": []string{"pwd"}, "exit_code": 0, "aggregated_output": e.repoB})
			}
			roll.add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "wrapper", "output": "complete"})
			if overlap {
				roll.done(turn).turn("next", e.repoB).user("Visit again").done("next").turn("last", e.repoA)
				turn = "last"
			}
			human := commit("manual")
			edit("second")
			fresh := commit("fresh")
			roll.done(turn).write(e, id)
			calls := map[string]int{}
			var records []string
			for _, r := range e.upload(st, []string{"codex"}).records() {
				switch confEventName(r.log) {
				case "codex.tool_result":
					call, _ := confAttr(r.attrs, "call_id")
					calls[call]++
				case semconv.TermaCommitEvent:
					sha, _ := confAttr(r.attrs, semconv.VCSRefHeadRevisionKey)
					records = append(records, sha)
				}
			}
			wantB := 0
			if coverage == "global" {
				wantB = 1
			}
			if calls["hidden"] != 0 || calls["wrapper"] != 0 || calls["manual"] != 1 || calls["fresh"] != 1 || calls["visit"] != wantB || calls["back"] != wantB {
				t.Errorf("unexpected results %v", calls)
			}
			if len(records) != 1 || records[0] != fresh {
				t.Fatalf("records %v, want only fresh %s, suppressed %s, manual %s", records, fresh, hidden, human)
			}
		})
	}
}

func TestHistoryCommitInputDoesNotBindWrapper(t *testing.T) {
	e := codexRoutingEnv(t)
	st := twoOrgState(e.now, true)
	st.Projects = st.Projects[2:]
	st.Projects[0].Policy.GitHooks = true
	id := confUUID("codex", "pending-wrapper", 1)
	roll := newCodexConfRollout(e).meta(id, e.repoA, nil).turn("turn", e.repoA).user("Record edits")
	item := func(v map[string]any) {
		roll.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "turn", "item": v})
	}
	item(map[string]any{"type": "FileChange", "id": "edit", "status": "completed", "cwd": e.repoB, "changes": map[string]any{filepath.Join(e.repoB, "note.txt"): map[string]string{"type": "add"}}})
	hookruntest.WriteFile(t, e.repoB, "note.txt", "Bird\n")
	commitGit(t, e.repoB, "add", "note.txt")
	out := commitGit(t, e.repoB, "-c", "user.name=Sample", "-c", "user.email=sample@example.test", "commit", "-m", "Bird")
	roll.add("response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "wrapper", "input": "run()"})
	args, _ := json.Marshal(map[string]string{"cmd": "git status", "workdir": e.repoB})
	roll.add("response_item", map[string]any{"type": "function_call", "name": "exec_command", "call_id": "pending", "arguments": string(args)})
	item(map[string]any{"type": "CommandExecution", "id": "pending", "status": "completed", "cwd": e.repoA, "command": []string{"git", "status"}, "exit_code": 0})
	item(map[string]any{"type": "CommandExecution", "id": "later", "status": "completed", "command": []string{"git", "commit", "-m", "Bird"}, "exit_code": 0, "aggregated_output": out})
	roll.add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "wrapper", "output": "done"})
	roll.done("turn").write(e, id)
	var repo string
	for _, r := range e.upload(st, []string{"codex"}).records() {
		if confEventName(r.log) == semconv.TermaCommitEvent {
			t.Error("credited a commit from B without a result routed there by the wrapper")
		}
		if call, _ := confAttr(r.attrs, "call_id"); call == "later" {
			repo, _ = confAttr(r.res, semconv.VCSRepositoryNameKey)
		}
	}
	if repo != "app" {
		t.Fatalf("later command assigned to %q, want app", repo)
	}
}
