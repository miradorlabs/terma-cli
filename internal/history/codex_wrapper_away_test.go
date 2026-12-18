package history

import (
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestHistoryCodexWrapperAwayFailsClosed(t *testing.T) {
	const marker = "MARKER_away_B_132"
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
			fileURL := func(dir string) string {
				return (&url.URL{Scheme: "file", Path: "/" + strings.TrimLeft(filepath.ToSlash(dir), "/")}).String()
			}
			encoded := fileURL(e.repoB)
			encoded = encoded[:len(encoded)-1] + "%62"
			places := []struct{ name, raw string }{
				{"percent", encoded},
				{"missing", fileURL(filepath.Join(e.home, "repo-gone"))},
				{"query", fileURL(e.repoB) + "?x=1"},
			}
			if runtime.GOOS != "windows" {
				places = append(places, struct{ name, raw string }{"space", fileURL(e.gitRepo("repo-b ", confRemoteB))})
			}
			type result struct{ repo, text string }
			want := map[string]map[string]result{}
			names := map[string]string{}
			i := 0
			for _, place := range places {
				for _, follower := range []string{"mcp", "a"} {
					i++
					name := place.name + "/" + follower
					next := map[string]any{"type": "CommandExecution", "id": "a", "cwd": e.repoA, "status": "completed", "command": []string{"cat", "seed.txt"}, "aggregated_output": marker}
					if follower == "mcp" {
						next = map[string]any{"type": "McpToolCall", "id": "plume", "server": "orchard", "tool": "plume", "status": "completed",
							"arguments": map[string]string{"bird": marker}, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": marker}}}}
					}
					b := map[string]any{"type": "CommandExecution", "id": "b", "cwd": place.raw, "status": "completed", "command": []string{"cat", "seed.txt"}, "aggregated_output": marker}
					id := confUUID("codex", "away", i)
					roll := newCodexConfRollout(e).meta(id, e.repoA, nil).turn("now", e.repoA).user(name)
					roll.add("response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "outer", "input": "script"})
					for _, item := range []map[string]any{b, next} {
						roll.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "now", "item": item})
					}
					roll.add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "outer", "output": marker}).usage(42).done("now").write(e, id)
					names[id] = name
					results := map[string]result{}
					if place.name == "percent" && projects["secret"] != "" {
						results["b"] = result{"secret", marker}
						if follower == "mcp" {
							results["plume"] = result{"secret", marker}
							results["outer"] = result{"secret", marker}
						}
					}
					want[id] = results
				}
			}
			for _, r := range e.upload(state, []string{"codex"}).records() {
				id := e.sessionOf(r.res, r.attrs)
				repo, _ := confAttr(r.res, semconv.VCSRepositoryNameKey)
				if strings.Contains(r.bytes(), marker) && (repo != "secret" || r.project != projects["secret"] || !strings.HasPrefix(names[id], "percent/")) {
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
