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
			command := func(id, dir, text string) map[string]any {
				return map[string]any{"type": "CommandExecution", "id": id, "cwd": dir, "status": "completed", "command": []string{"cat", "seed.txt"}, "aggregated_output": text}
			}
			event := func(turn string, item any) any {
				return map[string]any{"type": "item_completed", "turn_id": turn, "item": item}
			}
			mutate := func(key string, value any) []any {
				b := command("b", e.repoB, marker)
				b[key] = value
				return []any{event("now", b)}
			}
			encoded := fileURL(e.repoB)
			type result struct{ repo, text string }
			inB, echoB := map[string]result{"b": {"secret", marker}}, map[string]result{"plume": {"secret", marker}}
			awayB := map[string]result{"plume": {"secret", marker}, "outer": {"secret", marker}}
			started := map[string]any{"type": "item_started", "turn_id": "now", "item": map[string]any{"type": "CommandExecution", "id": "b", "cwd": fileURL(e.repoB), "status": "inProgress", "command": []string{"cat", "seed.txt"}, "source": "unified_exec_startup"}}
			rows := []struct {
				name   string
				lines  []any
				stored map[string]result
				mcp    map[string]result
			}{
				{"percent", []any{event("now", command("b", encoded[:len(encoded)-1]+"%62", marker))}, inB, map[string]result{"plume": {"secret", marker}, "outer": {"secret", marker}}},
				{"missing", []any{event("now", command("b", fileURL(filepath.Join(e.home, "repo-gone")), marker))}, nil, nil},
				{"query", []any{event("now", command("b", fileURL(e.repoB)+"?x=1", marker))}, nil, nil},
				{"cwd-object", mutate("cwd", map[string]string{"path": e.repoB}), nil, nil},
				{"duration-string", mutate("duration", "0.1s"), nil, nil},
				{"unknown-kind", mutate("type", "FutureTool"), nil, nil},
				{"empty-type", mutate("type", ""), nil, nil},
				{"missing-id", mutate("id", ""), nil, echoB},
				{"wrong-turn", []any{event("other", command("b", e.repoB, marker))}, nil, echoB},
				{"item-null", []any{event("now", nil)}, nil, nil},
				{"duplicate-id", []any{event("now", command("b", e.repoA, "local")), event("now", command("b", e.repoB, marker))}, map[string]result{"b": {"app", "local"}}, echoB},
				{"cwd-on-other-kind", mutate("type", "WebSearch"), nil, awayB},
				{"missing-event-type", []any{map[string]any{"turn_id": "now", "item": command("b", e.repoB, marker)}}, nil, awayB},
				{"unknown-top", []any{`{"type":"future_event","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"b","cwd":"` + encoded + `","status":"completed"}}}`}, nil, nil},
				{"started", []any{map[string]any{"type": "item_started", "item": map[string]any{"type": "CommandExecution", "id": "b", "cwd": e.repoB, "status": "in_progress"}}}, nil, awayB},
				{"interrupted", []any{started}, nil, awayB},
				{"file-pending", []any{event("now", map[string]any{"type": "FileChange", "id": "b", "status": "in_progress", "cwd": e.repoB})}, nil, awayB},
				{"mcp-pending", []any{event("now", map[string]any{"type": "McpToolCall", "id": "b", "status": "in_progress", "cwd": e.repoB})}, nil, awayB},
				{"compaction", mutate("type", "ContextCompaction"), nil, awayB},
				{"user", mutate("type", "UserMessage"), nil, awayB},
				{"cwd-number", mutate("cwd", 7), nil, nil},
				{"response-undecodable", []any{`{"type":"response_item","payload":{"type":"function_call","name":5,"call_id":"side","arguments":"` + marker + `"}}`}, nil, nil},
				{"line-undecodable", []any{`{"timestamp":7,"type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"side"}}`}, nil, nil},
				{"parallel", []any{event("now", command("b", e.repoB, marker)), event("now", command("a1", e.repoA, "local"))}, inB, nil},
			}
			if runtime.GOOS != "windows" {
				rows = append(rows, struct {
					name   string
					lines  []any
					stored map[string]result
					mcp    map[string]result
				}{"space", []any{event("now", command("b", fileURL(e.gitRepo("repo-b ", confRemoteB)), marker))}, nil, nil})
			}
			want := map[string]map[string]result{}
			names := map[string]string{}
			i := 0
			for _, row := range rows {
				for _, follower := range []string{"mcp", "a"} {
					i++
					name := row.name + "/" + follower
					next := command("a", e.repoA, marker)
					if follower == "mcp" {
						next = map[string]any{"type": "McpToolCall", "id": "plume", "server": "orchard", "tool": "plume", "status": "completed",
							"arguments": map[string]string{"bird": marker}, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": marker}}}}
					}
					id := confUUID("codex", "away", i)
					roll := newCodexConfRollout(e).meta(id, e.repoA, nil).turn("now", e.repoA).user(name)
					roll.add("response_item", map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "outer", "input": "script"})
					for _, step := range row.lines {
						if raw, ok := step.(string); ok {
							roll.lines = append(roll.lines, raw)
						} else {
							roll.add("event_msg", step.(map[string]any))
						}
					}
					roll.add("event_msg", map[string]any{"type": "item_completed", "turn_id": "now", "item": next})
					roll.add("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "outer", "output": marker}).usage(42).done("now").write(e, id)
					names[id] = name
					results := map[string]result{}
					for call, r := range row.stored {
						results[call] = r
					}
					if follower == "mcp" {
						for call, r := range row.mcp {
							results[call] = r
						}
					}
					for call, r := range results {
						if projects[r.repo] == "" {
							delete(results, call)
						}
					}
					want[id] = results
				}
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
