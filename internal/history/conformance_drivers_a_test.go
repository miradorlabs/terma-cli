package history

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func conformanceDrivers() map[string]conformanceDriver {
	return map[string]conformanceDriver{
		"claude":      claudeConformanceDriver(),
		"codex":       codexConformanceDriver(),
		"copilot":     copilotConformanceDriver(),
		"omp":         ompConformanceDriver(),
		"antigravity": antigravityConformanceDriver(),
		"grok":        grokConformanceDriver(),
		"opencode":    openCodeConformanceDriver(),
		"pi":          piConformanceDriver(),
		"muse":        museConformanceDriver(),
	}
}

func confJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func confLines(lines ...any) string {
	var out []string
	for _, l := range lines {
		out = append(out, confJSON(l))
	}
	return strings.Join(out, "\n") + "\n"
}

type claudeConfLine map[string]any

func claudeConfUser(id, cwd, ts string, content any, extra ...claudeConfLine) claudeConfLine {
	l := claudeConfLine{"type": "user", "uuid": "u-" + ts, "sessionId": id, "cwd": cwd, "timestamp": ts, "message": map[string]any{"role": "user", "content": content}}
	for _, e := range extra {
		for k, v := range e {
			l[k] = v
		}
	}
	return l
}

func claudeConfAssistant(id, cwd, ts, req, stop string, out int64, content []any, extra ...claudeConfLine) claudeConfLine {
	l := claudeConfLine{"type": "assistant", "uuid": "a-" + ts, "sessionId": id, "cwd": cwd, "timestamp": ts, "requestId": req,
		"message": map[string]any{"id": "msg-" + req, "role": "assistant", "model": "claude-opus-5-5", "stop_reason": stop, "content": content, "usage": map[string]any{"input_tokens": 10, "output_tokens": out}}}
	for _, e := range extra {
		for k, v := range e {
			l[k] = v
		}
	}
	return l
}

func claudeConfToolUse(id, command string) []any {
	return []any{map[string]any{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": command}}}
}

func claudeConfResult(id, text string) []any {
	return []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": text}}
}

func claudeConfText(text string) []any {
	return []any{map[string]any{"type": "text", "text": text}}
}

func claudeConfPath(e *confEnv, tag, id string, rel ...string) string {
	return filepath.Join(append([]string{e.home, ".claude", "projects", "-conf-" + strings.ToLower(tag), id}, rel...)...)
}

func claudeConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps:  conformanceCaps{signals: []string{sigNativeLogs, sigNativeTraces}, exactPass1Count: true, fork: true, subagent: true, multiCwd: true},
		calls: logCallSpec("api_request by (session.id, request_id || client_request_id)", "api_request", "output_tokens", "request_id", "client_request_id"),
		session: func(e *confEnv, tag, repo string) confSession {
			id := confID(tag, 1)
			c := "CNRY" + tag
			e.write(claudeConfPath(e, tag, id)+".jsonl", confLines(
				claudeConfUser(id, repo, "2026-11-27T10:00:00Z", c+"PROMPT"),
				claudeConfAssistant(id, repo, "2026-11-27T10:00:01Z", "req-"+tag+"-1", "tool_use", 11, claudeConfToolUse("tu-1", "echo "+c+"TOOLARG")),
				claudeConfUser(id, repo, "2026-11-27T10:00:02Z", claudeConfResult("tu-1", c+"TOOLRES"), claudeConfLine{"toolUseResult": map[string]any{"stdout": c + "STDOUT"}}),
				claudeConfAssistant(id, repo, "2026-11-27T10:00:03Z", "req-"+tag+"-2", "end_turn", 23, claudeConfText(c+"REPLY")),
				claudeConfUser(id, repo, "2026-11-27T10:00:04Z", "<command-message>"+c+"CMD</command-message>\n<command-name>/"+c+"CMD</command-name>\n<command-args>"+c+"ARG</command-args>"),
				claudeConfUser(id, repo, "2026-11-27T10:00:05Z", "<local-command-stdout>"+c+"LOCAL</local-command-stdout>"),
				claudeConfUser(id, repo, "2026-11-27T10:00:06Z", "<bash-stdout>"+c+"BASH</bash-stdout><bash-stderr></bash-stderr><bash-exit-code>1</bash-exit-code>"),
				claudeConfUser(id, repo, "2026-11-27T10:00:07Z", "<command-name>/compact</command-name>\n<command-args>"+c+"BUILTIN</command-args>"),
			))
			return confSession{id: id, prompt: []string{c + "PROMPT", c + "REPLY", c + "CMD", c + "ARG"}, tool: []string{c + "TOOLARG", c + "STDOUT"}, never: []string{c + "TOOLRES", c + "LOCAL", c + "BASH", c + "BUILTIN"}, tokens: []int64{11, 23}}
		},
		fork: func(e *confEnv, tag string) confFork {
			orig, fork := confID(tag, 1), confID(tag, 2)
			c := "CNRY" + tag
			e.write(claudeConfPath(e, tag, orig)+".jsonl", confLines(
				claudeConfUser(orig, e.repoA, "2026-11-27T10:00:00Z", c+"PREFORK"),
				claudeConfAssistant(orig, e.repoA, "2026-11-27T10:00:01Z", "req-pre", "end_turn", 7, claudeConfText("ok")),
			))
			e.write(claudeConfPath(e, tag, fork)+".jsonl", confLines(
				claudeConfUser(fork, e.repoA, "2026-11-27T10:00:00Z", c+"PREFORK"),
				claudeConfAssistant(fork, e.repoA, "2026-11-27T10:00:01Z", "req-pre", "end_turn", 7, claudeConfText("ok"), claudeConfLine{"requestSessionId": orig}),
				claudeConfUser(fork, e.repoA, "2026-11-27T11:00:00Z", c+"POSTFORK"),
				claudeConfAssistant(fork, e.repoA, "2026-11-27T11:00:01Z", "req-post", "end_turn", 19, claudeConfText("ok")),
			))
			return confFork{origID: orig, forkID: fork, preFork: []string{c + "PREFORK"}, postFork: []string{c + "POSTFORK"}, postTokens: []int64{19}}
		},
		subagent: func(e *confEnv, tag string) confSubagent {
			id := confID(tag, 1)
			c := "CNRY" + tag
			agent := claudeConfLine{"agentId": "x1", "isSidechain": true}
			e.write(claudeConfPath(e, tag, id)+".jsonl", confLines(
				claudeConfUser(id, e.repoA, "2026-11-27T10:00:00Z", c+"HUMAN"),
				claudeConfAssistant(id, e.repoA, "2026-11-27T10:00:01Z", "req-parent", "tool_use", 5, []any{map[string]any{"type": "tool_use", "id": "tu-agent", "name": "Agent", "input": map[string]any{"prompt": c + "BRIEF"}}}),
			))
			e.write(claudeConfPath(e, tag, id, "subagents", "agent-x1.jsonl"), confLines(
				claudeConfUser(id, e.repoA, "2026-11-27T10:00:02Z", c+"BRIEF", agent),
				claudeConfAssistant(id, e.repoA, "2026-11-27T10:00:03Z", "req-child", "tool_use", 9, claudeConfToolUse("tu-c", "echo "+c+"CHILD"), agent),
				claudeConfUser(id, e.repoA, "2026-11-27T10:00:04Z", claudeConfResult("tu-c", "done"), agent),
			))
			return confSubagent{parentID: id, childID: id, parentPrompt: c + "HUMAN", brief: c + "BRIEF", child: c + "CHILD", parentTokens: []int64{5}, childTokens: 9, childMarkKey: "agent_id", childMarkValue: "x1"}
		},
		split: func(e *confEnv, tag string) confSplit {
			id := confID(tag, 1)
			c := "CNRY" + tag
			e.write(claudeConfPath(e, tag, id)+".jsonl", confLines(
				claudeConfUser(id, e.repoA, "2026-11-27T10:00:00Z", c+"APROMPT"),
				claudeConfAssistant(id, e.repoA, "2026-11-27T10:00:01Z", "req-a1", "tool_use", 3, claudeConfToolUse("tu-a", "echo "+c+"ADONE")),
				claudeConfUser(id, e.repoA, "2026-11-27T10:00:02Z", claudeConfResult("tu-a", "done")),
				claudeConfAssistant(id, e.repoA, "2026-11-27T10:00:03Z", "req-a2", "tool_use", 4, claudeConfToolUse("tu-s", "echo "+c+"ASPLIT")),
				claudeConfUser(id, e.repoB, "2026-11-27T10:00:04Z", claudeConfResult("tu-s", c+"ASPLITRES")),
				claudeConfUser(id, e.repoB, "2026-11-27T10:00:05Z", c+"BPROMPT"),
				claudeConfAssistant(id, e.repoB, "2026-11-27T10:00:06Z", "req-b1", "end_turn", 6, claudeConfText("ok")),
			))
			return confSplit{id: id, inA: []string{c + "APROMPT", c + "ADONE"}, inB: []string{c + "BPROMPT"}, nowhere: []string{c + "ASPLIT"}, tokensA: []int64{3, 4}, tokensB: []int64{6}}
		},
	}
}

type antigravityConfStep map[string]any

func antigravityConfAppData(e *confEnv) string {
	return filepath.Join(e.home, ".gemini", "antigravity-cli")
}

func antigravityConfWrite(e *confEnv, id, title string, steps []antigravityConfStep) {
	e.t.Helper()
	var lines []any
	for i, s := range steps {
		s["step_index"] = i
		if _, ok := s["created_at"]; !ok {
			s["created_at"] = "2026-11-27T10:00:" + strconv.Itoa(10+i) + "Z"
		}
		lines = append(lines, s)
	}
	appData := antigravityConfAppData(e)
	e.write(filepath.Join(appData, "brain", id, ".system_generated", "logs", "transcript_full.jsonl"), confLines(lines...))
	if title != "" {
		e.write(filepath.Join(appData, "annotations", id+".pbtxt"), `title: "`+title+`"`+"\n")
	}
}

func antigravityConfSummary(e *confEnv, id, parentID, agentName, folder, remote string) {
	e.t.Helper()
	var ws, repo, s, meta, agent, entry []byte
	ws = protowire.AppendTag(ws, 1, protowire.BytesType)
	ws = protowire.AppendString(ws, (&url.URL{Scheme: "file", Path: filepath.ToSlash(folder)}).String())
	repo = protowire.AppendTag(repo, 2, protowire.BytesType)
	repo = protowire.AppendString(repo, remote)
	ws = protowire.AppendTag(ws, 3, protowire.BytesType)
	ws = protowire.AppendBytes(ws, repo)
	s = protowire.AppendTag(s, 9, protowire.BytesType)
	s = protowire.AppendBytes(s, ws)
	if parentID != "" {
		meta = protowire.AppendTag(meta, 5, protowire.BytesType)
		meta = protowire.AppendString(meta, parentID)
	}
	agent = protowire.AppendTag(agent, 1, protowire.BytesType)
	agent = protowire.AppendString(agent, agentName)
	meta = protowire.AppendTag(meta, 8, protowire.BytesType)
	meta = protowire.AppendBytes(meta, agent)
	s = protowire.AppendTag(s, 17, protowire.BytesType)
	s = protowire.AppendBytes(s, meta)
	entry = protowire.AppendTag(entry, 1, protowire.BytesType)
	entry = protowire.AppendString(entry, id)
	entry = protowire.AppendTag(entry, 2, protowire.BytesType)
	entry = protowire.AppendBytes(entry, s)
	path := filepath.Join(antigravityConfAppData(e), "jetbox_summaries_proto.pb")
	prev, _ := os.ReadFile(path)
	all := protowire.AppendTag(prev, 1, protowire.BytesType)
	all = protowire.AppendBytes(all, entry)
	e.write(path, string(all))
}

func antigravityConfRemote(e *confEnv, repo string) string {
	switch repo {
	case e.repoB:
		return confRemoteB
	case e.repoC:
		return confRemoteC
	}
	return confRemoteA
}

func antigravityConfPlanner(out int64, content string, calls ...map[string]any) antigravityConfStep {
	s := antigravityConfStep{"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "model": "m", "output_tokens": out}
	if content != "" {
		s["content"] = content
	}
	if len(calls) > 0 {
		s["tool_calls"] = calls
	}
	return s
}

func antigravityConfGeneric(content string) antigravityConfStep {
	return antigravityConfStep{"source": "MODEL", "type": "GENERIC", "status": "DONE", "content": content}
}

func antigravityConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps:  conformanceCaps{signals: []string{sigSupplemental}, exactPass1Count: true, subagent: true, parentPresent: true, parentLinkKey: semconv.TermaSessionParentIDKey, admitPath: true, filesTouched: true},
		calls: logCallSpec("terma.model_call by (session.id, terma.model_call.id)", semconv.TermaModelCallEvent, semconv.GenAIUsageOutputTokensKey, semconv.TermaModelCallIDKey),
		session: func(e *confEnv, tag, repo string) confSession {
			id := confID(tag, 1)
			c := "CNRY" + tag
			antigravityConfWrite(e, id, c+"TITLE", []antigravityConfStep{
				{"type": "USER_INPUT", "content": c + "PROMPT"},
				antigravityConfPlanner(11, "", map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "echo " + c + "TOOLARG"}}),
				antigravityConfGeneric(c + "TOOLRES"),
				antigravityConfPlanner(23, c+"REPLY"),
			})
			antigravityConfSummary(e, id, "", "", repo, antigravityConfRemote(e, repo))
			return confSession{id: id, prompt: []string{c + "PROMPT", c + "REPLY", c + "TITLE"}, tool: []string{c + "TOOLARG", c + "TOOLRES"}, tokens: []int64{11, 23}}
		},
		subagent: func(e *confEnv, tag string) confSubagent {
			parent, child := confID(tag, 1), confID(tag, 2)
			c := "CNRY" + tag
			antigravityConfWrite(e, parent, "", []antigravityConfStep{{"type": "USER_INPUT", "content": c + "HUMAN"}, antigravityConfPlanner(5, "ok")})
			antigravityConfSummary(e, parent, "", "", e.repoA, confRemoteA)
			antigravityConfWrite(e, child, "", []antigravityConfStep{{"type": "USER_INPUT", "content": c + "BRIEF"}, antigravityConfPlanner(9, c+"CHILD")})
			antigravityConfSummary(e, child, parent, "research", e.repoA, confRemoteA)
			return confSubagent{parentID: parent, childID: child, parentPrompt: c + "HUMAN", brief: c + "BRIEF", child: c + "CHILD", parentTokens: []int64{5}, childTokens: 9}
		},
		edits: func(e *confEnv, tag string, targets []string) string {
			id := confID(tag, 1)
			steps := []antigravityConfStep{{"type": "USER_INPUT", "content": "edit"}}
			var calls []map[string]any
			for _, t := range targets {
				calls = append(calls, map[string]any{"name": "write_to_file", "args": map[string]any{"TargetFile": t, "CodeContent": "x"}})
			}
			steps = append(steps, antigravityConfPlanner(3, "", calls...))
			for range targets {
				steps = append(steps, antigravityConfStep{"source": "SYSTEM", "type": "CODE_ACTION", "status": "DONE"})
			}
			antigravityConfWrite(e, id, "", append(steps, antigravityConfPlanner(4, "done")))
			antigravityConfSummary(e, id, "", "", e.repoA, confRemoteA)
			return id
		},
		paths: func(e *confEnv, tag string, batches [][]string) confPaths {
			id := confID(tag, 1)
			c := "CNRY" + tag
			p := confPaths{id: id}
			steps := []antigravityConfStep{{"type": "USER_INPUT", "content": "read"}}
			for b, batch := range batches {
				var calls []map[string]any
				var args, results []string
				for i, target := range batch {
					arg, res := c+"ARG"+strconv.Itoa(b)+strconv.Itoa(i), c+"RES"+strconv.Itoa(b)+strconv.Itoa(i)
					calls = append(calls, map[string]any{"name": "read_file", "args": map[string]any{"Path": target, "Note": arg}})
					args, results = append(args, arg), append(results, res)
				}
				steps = append(steps, antigravityConfPlanner(int64(3+b), "", calls...))
				for _, res := range results {
					steps = append(steps, antigravityConfGeneric(res))
				}
				p.args, p.results = append(p.args, args), append(p.results, results)
			}
			antigravityConfWrite(e, id, "", append(steps, antigravityConfPlanner(9, "done")))
			antigravityConfSummary(e, id, "", "", e.repoA, confRemoteA)
			return p
		},
	}
}
