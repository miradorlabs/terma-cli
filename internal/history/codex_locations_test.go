package history

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestHistoryCodexResultLocations(t *testing.T) {
	for _, policy := range []string{"only-a", "global", "separate"} {
		t.Run(policy, func(t *testing.T) {
			e := codexRoutingEnv(t)
			state := twoOrgState(e.now, true)
			own := "project-a"
			switch policy {
			case "only-a":
				state.Projects = state.Projects[:1]
			case "global":
				state.Projects = state.Projects[2:]
				own = "project-p"
			case "separate":
				state.Projects = state.Projects[:2]
			}
			sub, child, sibling := filepath.Join(e.repoA, "sub"), filepath.Join(e.repoA, "sub", "inner"), filepath.Join(e.repoA, "adjacent")
			nested := e.gitRepo(filepath.Join("repo-a", "nested"), confRemoteB)
			plain, link := filepath.Join(e.home, "plain"), filepath.Join(e.repoA, "link")
			for _, dir := range []string{child, sibling, plain} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			linked := e.symlink(e.repoB, link)
			type expected struct{ project, repo, text string }
			type session struct {
				turn, result string
				away         int
				want         map[string]expected
				starts       int
			}
			sessions := map[string]session{}
			for i, tc := range []struct {
				name, turn, dir, repo, marker, chunk string
				nanos, tokens                        int
			}{
				{"foreignretry", e.repoA, e.repoB, "secret", "UNIQUE_FOREIGN_foreignretry_127\n", "7cd157", 10379, 8},
				{"linkretry", e.repoA, link, "secret", "UNIQUE_FOREIGN_linkretry_127\n", "634ee2", 10310, 8},
				{"nestedretry", e.repoA, nested, "secret", "UNIQUE_FOREIGN_nestedretry_127\n", "2ea0af", 17223, 8},
				{"tmp", e.repoA, plain, "", "UNIQUE_CASE_tmp_127\n", "edf07d", 17944, 5},
				{"parent", sub, e.repoA, "app", "UNIQUE_CASE_parent_127\n", "f1c220", 11371, 6},
				{"sibling", sub, sibling, "app", "UNIQUE_CASE_sibling_127\n", "caa617", 11713, 6},
				{"child", e.repoA, sub, "app", "UNIQUE_CASE_child_127\n", "3b01f3", 11883, 6},
				{"subdir", e.repoA, child, "app", "ONLY_subdir_127\n", "c67a2d", 11392, 4},
				{"move2", e.repoA, child, "app", "ONLY_move2_127\n", "81df39", 11472, 4},
				{"moved", sub, child, "app", "ONLY_moved_127\n", "e08d05", 12404, 4},
				{"deleted", e.repoA, filepath.Join(sub, "gone"), "app", "ONLY_deleted_127\n", "d757fc", 11491, 5},
				{"foreign", e.repoA, e.repoB, "secret", "UNIQUE_FOREIGN_foreign_127\n", "82b0e2", 10119, 7},
				{"link", e.repoA, link, "secret", "UNIQUE_FOREIGN_link_127\n", "40b6e4", 13706, 6},
				{"nested", e.repoA, nested, "secret", "UNIQUE_FOREIGN_nested_127\n", "712c9f", 11491, 7},
			} {
				if tc.dir == link && !linked {
					continue
				}
				id := confUUID("codex", "location", i+1)
				start, starts := tc.turn, 1
				if tc.name == "move2" {
					start, starts = sub, 2
				}
				roll := newCodexConfRollout(e).add("session_meta", map[string]any{"id": id, "cwd": start, "git": map[string]string{"repository_url": confRemoteA}})
				if start != tc.turn {
					roll.turn("before", start).user("previous").done("before")
				}
				path := filepath.ToSlash(tc.dir)
				u := url.URL{Scheme: "file", Path: "/" + strings.TrimLeft(path, "/")}
				printed := fmt.Sprintf(`{"chunk_id":"%s","wall_time_seconds":%s,"exit_code":0,"original_token_count":%d,"output":%q}`, tc.chunk, strings.TrimRight(fmt.Sprintf("0.%09d", tc.nanos), "0"), tc.tokens, tc.marker)
				wrapper := "Script completed\nWall time 0.1 seconds\nOutput:\n\n" + printed
				inner := fmt.Sprintf("Chunk ID: %s\nWall time: 0.0000 seconds\nProcess exited with code 0\nOriginal token count: %d\nOutput:\n%s", tc.chunk, tc.tokens, tc.marker)
				roll.turn("now", tc.turn).user("local prompt").
					add("response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "outer", "input": "text(await tools.exec_command({cmd:'cat seed'}))"}).
					add("event_msg", map[string]any{"type": "item_completed", "turn_id": "now", "item": map[string]any{"type": "CommandExecution", "id": "inner", "status": "completed", "cwd": u.String(), "command": []string{"cat", "seed"}, "aggregated_output": tc.marker, "exit_code": 0, "duration": map[string]int{"nanos": tc.nanos}}}).
					add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "outer", "output": wrapper}).usage(42).done("now").write(e, id)
				want := map[string]expected{}
				if tc.repo == "app" || policy == "global" || policy == "separate" && tc.repo == "secret" {
					target := own
					if policy == "separate" && tc.repo == "secret" {
						target = "project-b"
					}
					want["inner"] = expected{target, tc.repo, inner}
					want["outer"] = expected{target, tc.repo, wrapper}
				}
				away := 0
				if tc.repo != "app" {
					away = 2
				}
				sessions[id] = session{tc.turn, tc.name, away, want, starts}
			}
			for _, f := range e.discover() {
				s := sessions[f.SessionID]
				for _, scan := range []bool{true, false} {
					n, away := 0, 0
					err := e.src.ReadHistory(t.Context(), f, agents.HistoryReadOptions{ScanOnly: scan}, func(seg agents.HistorySegment) error {
						if seg.SessionID != f.SessionID {
							t.Fatalf("session changed to %s", seg.SessionID)
						}
						if seg.Cwd == s.turn || seg.Cwd == sub {
							n += seg.RecordCount
						} else {
							away += seg.RecordCount
						}
						return nil
					})
					if err != nil || n+away != s.starts*2+3 || away != s.away {
						t.Errorf("%s scan=%t turn=%d away=%d err=%v", s.result, scan, n, away, err)
					}
				}
			}
			counts := map[string]int{}
			for _, r := range e.upload(state, []string{"codex"}).records() {
				id := e.sessionOf(r.res, r.attrs)
				s, ok := sessions[id]
				if !ok {
					t.Fatalf("unexpected session %s", id)
				}
				repo, _ := confAttr(r.res, semconv.VCSRepositoryNameKey)
				kind := confEventName(r.log)
				if kind == "codex.tool_result" {
					call, _ := confAttr(r.attrs, "call_id")
					out, _ := confAttr(r.attrs, "output")
					got := expected{r.project, repo, out}
					if want, ok := s.want[call]; !ok || got != want {
						t.Errorf("%s %s got %q want %q", s.result, call, got, want)
					}
					delete(s.want, call)
					continue
				}
				if r.project != own || repo != "app" {
					t.Errorf("%s turn event %s went to %s/%s", s.result, kind, r.project, repo)
				}
				counts[id+kind]++
				if kind == "codex.sse_event" {
					if n, _ := confAttr(r.attrs, "tool_token_count"); n != "1084" {
						t.Errorf("tokens=%s", n)
					}
				}
			}
			for id, s := range sessions {
				if len(s.want) != 0 || counts[id+"codex.sse_event"] != 1 || counts[id+"codex.conversation_starts"] != s.starts || counts[id+"codex.user_prompt"] != s.starts {
					t.Errorf("%s missing %v or wrong turn counts %d/%d/%d", s.result, s.want, counts[id+"codex.sse_event"], counts[id+"codex.conversation_starts"], counts[id+"codex.user_prompt"])
				}
			}
		})
	}
}

func TestHistoryCodexWrapperOrder(t *testing.T) {
	const marker = "MARKER_L_mcpEcho_B_129"
	for _, policy := range []string{"only-a", "global", "separate"} {
		t.Run(policy, func(t *testing.T) {
			e := codexRoutingEnv(t)
			state := twoOrgState(e.now, true)
			projects := map[string]string{"app": "project-a", "secret": "project-b"}
			switch policy {
			case "only-a":
				state.Projects = state.Projects[:1]
				delete(projects, "secret")
			case "global":
				state.Projects = state.Projects[2:]
				projects["app"], projects["secret"] = "project-p", "project-p"
			}
			command := func(id, dir, text string) map[string]any {
				return map[string]any{"type": "CommandExecution", "id": id, "cwd": dir, "status": "completed", "command": []string{"cat", "seed.txt"}, "aggregated_output": text}
			}
			mcp := func(text string) map[string]any {
				return map[string]any{"type": "McpToolCall", "id": "plume", "server": "orchard", "tool": "plume", "status": "completed",
					"arguments": map[string]string{"bird": text}, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}}
			}
			a, b := command("a", e.repoA, "local"), command("b", e.repoB, marker)
			type result struct{ repo, text string }
			want := map[string]map[string]result{}
			names := map[string]string{}
			for i, tc := range []struct {
				name          string
				first, second map[string]any
				results       map[string]result
			}{
				{"echo", b, mcp(marker), map[string]result{"plume": {"secret", marker}, "outer": {"secret", marker}}},
				{"mcpAfterB", b, mcp("opal"), map[string]result{"plume": {"secret", "opal"}, "outer": {"secret", marker}}},
				{"mcpB", mcp("opal"), b, map[string]result{"plume": {"app", "opal"}}},
				{"mixBA", b, a, map[string]result{}},
				{"mixAB", a, b, map[string]result{"a": {"app", "local"}}},
			} {
				id := confUUID("codex", tc.name, i+1)
				roll := newCodexConfRollout(e).meta(id, e.repoA, nil).turn("now", e.repoA).user(tc.name)
				roll.add("response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "outer", "input": "script"})
				for _, item := range []map[string]any{tc.first, tc.second} {
					roll.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "now", "item": item})
				}
				roll.add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "outer", "output": marker}).usage(42).done("now").write(e, id)
				names[id] = tc.name
				tc.results["b"] = result{"secret", marker}
				for call, expected := range tc.results {
					if projects[expected.repo] == "" {
						delete(tc.results, call)
					}
				}
				want[id] = tc.results
			}
			for _, r := range e.upload(state, []string{"codex"}).records() {
				id := e.sessionOf(r.res, r.attrs)
				repo, _ := confAttr(r.res, semconv.VCSRepositoryNameKey)
				if strings.Contains(r.bytes(), marker) && (repo != "secret" || r.project != projects["secret"]) {
					t.Errorf("%s B marker in %s/%s", names[id], r.project, repo)
				}
				if confEventName(r.log) != "codex.tool_result" {
					continue
				}
				call, _ := confAttr(r.attrs, "call_id")
				text, _ := confAttr(r.attrs, "output")
				expected, ok := want[id][call]
				if !ok || r.project != projects[repo] || expected != (result{repo, text}) {
					t.Errorf("%s %s got %s/%s %q want %v", names[id], call, r.project, repo, text, expected)
				}
				delete(want[id], call)
			}
			for id, missing := range want {
				if len(missing) != 0 {
					t.Errorf("%s missing %v", names[id], missing)
				}
			}
		})
	}
}
