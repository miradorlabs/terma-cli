package history

import (
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func confUUID(source, tag string, n int) string {
	return fmt.Sprintf("%08x-%04x-4000-8000-%012x", crc32.ChecksumIEEE([]byte(source+":"+tag)), len(source), n)
}

type codexConfRollout struct {
	at    time.Time
	lines []string
}

func newCodexConfRollout(e *confEnv) *codexConfRollout {
	return &codexConfRollout{at: e.now.Add(-30 * time.Hour)}
}

func (r *codexConfRollout) add(typ string, payload map[string]any) *codexConfRollout {
	r.at = r.at.Add(time.Second)
	b, _ := json.Marshal(map[string]any{"timestamp": r.at.UTC().Format(time.RFC3339Nano), "type": typ, "payload": payload})
	r.lines = append(r.lines, string(b))
	return r
}

func (r *codexConfRollout) meta(id, cwd string, source any) *codexConfRollout {
	p := map[string]any{"id": id, "cwd": cwd, "originator": "codex_cli_rs", "cli_version": "0.159.3"}
	if source != nil {
		p["source"] = source
	}
	return r.add("session_meta", p)
}

func (r *codexConfRollout) turn(id, cwd string) *codexConfRollout {
	r.add("event_msg", map[string]any{"type": "task_started", "turn_id": id})
	return r.add("turn_context", map[string]any{"turn_id": id, "cwd": cwd, "model": "gpt-6-astra"})
}

func (r *codexConfRollout) user(text string) *codexConfRollout {
	return r.add("response_item", map[string]any{"type": "message", "role": "user", "content": []map[string]any{{"type": "input_text", "text": text}}})
}

func (r *codexConfRollout) reply(text string) *codexConfRollout {
	return r.add("response_item", map[string]any{"type": "message", "role": "assistant", "content": []map[string]any{{"type": "output_text", "text": text}}})
}

func (r *codexConfRollout) call(id, name, args string) *codexConfRollout {
	b, _ := json.Marshal(map[string]string{"cmd": args})
	return r.add("response_item", map[string]any{"type": "function_call", "call_id": id, "name": name, "arguments": string(b)})
}

func (r *codexConfRollout) result(id, out string) *codexConfRollout {
	return r.add("response_item", map[string]any{"type": "function_call_output", "call_id": id, "output": out})
}

func (r *codexConfRollout) usage(out int64) *codexConfRollout {
	return r.add("token_usage_record", map[string]any{"usage": map[string]any{"input_tokens": 1000 + out, "cached_input_tokens": 0, "output_tokens": out, "reasoning_output_tokens": 0, "total_tokens": 1000 + 2*out}})
}

func (r *codexConfRollout) done(turn string) *codexConfRollout {
	return r.add("event_msg", map[string]any{"type": "task_complete", "turn_id": turn})
}

func (r *codexConfRollout) write(e *confEnv, id string) {
	e.write(filepath.Join(e.home, ".codex", "sessions", "2026", "11", "27", "rollout-2026-11-27T10-00-00-"+id+".jsonl"), strings.Join(r.lines, "\n")+"\n")
}

func codexConformanceCalls() modelCallSpec {
	return modelCallSpec{what: "codex.sse_event response.completed by (conversation.id, TimeUnixNano)", calls: func(u *confCapture, sessionOf func(res, attrs []*commonpb.KeyValue) string) ([]confCall, []string) {
		var calls []confCall
		for _, r := range u.records() {
			if r.log == nil || confEventName(r.log) != "codex.sse_event" {
				continue
			}
			if kind, _ := confAttr(r.attrs, "event.kind"); kind != "response.completed" {
				continue
			}
			sid := sessionOf(r.res, r.attrs)
			tok, _ := confAttr(r.attrs, "output_token_count")
			n, _ := strconv.ParseInt(tok, 10, 64)
			key := ""
			if sid != "" && r.log.GetTimeUnixNano() > 0 {
				key = sid + "|" + strconv.FormatUint(r.log.GetTimeUnixNano(), 10)
			}
			calls = append(calls, confCall{session: sid, project: r.project, key: key, tokens: n})
		}
		return calls, nil
	}}
}

func codexConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps: conformanceCaps{
			signals:     []string{sigNativeLogs, sigSupplemental},
			sessionKeys: []string{"conversation.id", semconv.SessionIDKey},
			subagent:    true,
			multiCwd:    true,
		},
		calls: codexConformanceCalls(),
		session: func(e *confEnv, tag, repo string) confSession {
			id := confUUID("codex", tag, 1)
			c := "CNRY" + tag
			r := newCodexConfRollout(e).meta(id, repo, nil).turn("turn-1", repo).
				user(c+"PROMPT").call("call-1", "exec_command", "echo "+c+"TOOLARG").usage(11).result("call-1", c+"TOOLRES").
				reply(c + "REPLY").usage(23).done("turn-1")
			r.write(e, id)
			return confSession{id: id, prompt: []string{c + "PROMPT", c + "REPLY"}, tool: []string{c + "TOOLARG", c + "TOOLRES"}, tokens: []int64{11, 23}}
		},
		subagent: func(e *confEnv, tag string) confSubagent {
			parent, child := confUUID("codex", tag, 1), confUUID("codex", tag, 2)
			c := "CNRY" + tag
			newCodexConfRollout(e).meta(parent, e.repoA, nil).turn("turn-p", e.repoA).
				user(c+"PARENT").call("call-spawn", "spawn_agent", c+"BRIEF").usage(5).result("call-spawn", "spawned "+child).
				reply(c+"PARENTREPLY").usage(7).done("turn-p").write(e, parent)
			source := map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": parent, "depth": 1, "agent_nickname": "Holt"}}}
			newCodexConfRollout(e).meta(child, e.repoA, source).turn("turn-c", e.repoA).
				user(c+"BRIEF").reply(c+"CHILD").usage(9).done("turn-c").write(e, child)
			return confSubagent{parentID: parent, childID: child, parentPrompt: c + "PARENT", brief: c + "BRIEF", child: c + "CHILD", parentTokens: []int64{5, 7}, childTokens: 9}
		},
		split: func(e *confEnv, tag string) confSplit {
			id := confUUID("codex", tag, 1)
			c := "CNRY" + tag
			newCodexConfRollout(e).meta(id, e.repoA, nil).turn("turn-a", e.repoA).
				user(c+"APROMPT").call("call-done", "exec_command", "echo "+c+"ADONEARG").result("call-done", c+"ADONERES").usage(3).
				call("call-split", "exec_command", "echo "+c+"SPLITARG").
				turn("turn-b", e.repoB).user(c+"BPROMPT").result("call-split", c+"SPLITRES").usage(4).done("turn-b").write(e, id)
			return confSplit{id: id, inA: []string{c + "APROMPT", c + "ADONEARG", c + "ADONERES"}, inB: []string{c + "BPROMPT"}, nowhere: []string{c + "SPLITARG", c + "SPLITRES"}, tokensA: []int64{3}, tokensB: []int64{4}}
		},
	}
}

type grokConfLines struct {
	id  string
	seq int
	at  time.Time
	out []string
}

func newGrokConfLines(e *confEnv, id string) *grokConfLines {
	return &grokConfLines{id: id, at: e.now.Add(-30 * time.Hour)}
}

func (l *grokConfLines) add(update map[string]any) *grokConfLines {
	l.seq++
	l.at = l.at.Add(time.Second)
	b, _ := json.Marshal(map[string]any{"timestamp": l.at.Unix(), "timestamp_us": l.at.UnixMicro(), "method": "session/update",
		"params": map[string]any{"sessionId": l.id, "update": update, "_meta": map[string]any{"eventId": l.id + "-" + strconv.Itoa(l.seq), "agentTimestampMs": l.at.UnixMilli()}}})
	l.out = append(l.out, string(b))
	return l
}

func (l *grokConfLines) user(text string) *grokConfLines {
	return l.add(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]any{"type": "text", "text": text}, "_meta": map[string]any{"modelId": "grok-4.7", "promptIndex": 0}})
}

func (l *grokConfLines) reply(text string) *grokConfLines {
	return l.add(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}})
}

func (l *grokConfLines) tool(id, name string, input map[string]any, output any) *grokConfLines {
	l.add(map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "rawInput": input, "_meta": map[string]any{"x.ai/tool": map[string]any{"name": name}}})
	return l.add(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed", "rawOutput": output})
}

func (l *grokConfLines) done(promptID string, out int64) *grokConfLines {
	mu := map[string]any{"inputTokens": 100 + out, "outputTokens": out, "totalTokens": 100 + 2*out, "cachedReadTokens": 0, "cacheCreationTokens": 0, "reasoningTokens": 0, "modelCalls": 1, "apiDurationMs": 900, "costUsdTicks": 120000}
	usage := map[string]any{"modelUsage": map[string]any{"grok-4.7-build": mu}}
	for k, v := range mu {
		usage[k] = v
	}
	return l.add(map[string]any{"sessionUpdate": "turn_completed", "prompt_id": promptID, "stop_reason": "end_turn", "elapsed_ms": 2000, "usage": usage})
}

func grokConfSession(e *confEnv, cwd, id string, summary map[string]any, lines []string) string {
	dir := filepath.Join(e.home, ".grok", "sessions", strings.ReplaceAll(url.QueryEscape(cwd), "+", "%20"), id)
	s := map[string]any{"info": map[string]any{"id": id, "cwd": cwd}, "created_at": e.now.Add(-30 * time.Hour).Format(time.RFC3339Nano),
		"updated_at": e.now.Add(-25 * time.Hour).Format(time.RFC3339Nano), "current_model_id": "grok-4.7", "session_kind": "headless"}
	for k, v := range summary {
		s[k] = v
	}
	b, _ := json.Marshal(s)
	e.write(filepath.Join(dir, "summary.json"), string(b))
	e.write(filepath.Join(dir, "updates.jsonl"), strings.Join(lines, "\n")+"\n")
	return dir
}

func grokConformanceCalls() modelCallSpec {
	return modelCallSpec{what: "grok_code.api_request by (resource service.instance.id, integer event.sequence)", calls: func(u *confCapture, sessionOf func(res, attrs []*commonpb.KeyValue) string) ([]confCall, []string) {
		var calls []confCall
		for _, r := range u.records() {
			if r.log == nil || confEventName(r.log) != "grok_code.api_request" {
				continue
			}
			inst, _ := confAttr(r.res, "service.instance.id")
			seq := ""
			for _, kv := range r.attrs {
				if v, ok := kv.GetValue().GetValue().(*commonpb.AnyValue_IntValue); ok && kv.GetKey() == "event.sequence" {
					seq = strconv.FormatInt(v.IntValue, 10)
				}
			}
			tok, _ := confAttr(r.attrs, "output_tokens")
			n, _ := strconv.ParseInt(tok, 10, 64)
			key := ""
			if inst != "" && seq != "" {
				key = inst + "|" + seq
			}
			calls = append(calls, confCall{session: sessionOf(r.res, r.attrs), project: r.project, key: key, tokens: n})
		}
		return calls, nil
	}}
}

func grokConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps: conformanceCaps{
			signals:         []string{sigNativeLogs, sigSupplemental},
			exactPass1Count: true,
			sessionKeys:     []string{semconv.SessionIDKey},
			fork:            true,
			subagent:        true,
			parentLinkKey:   semconv.TermaSessionParentIDKey,
			filesTouched:    true,
			touchedAlso:     []string{"https:/example.com/secret.go"},
		},
		calls: grokConformanceCalls(),
		session: func(e *confEnv, tag, repo string) confSession {
			id := confUUID("grok", tag, 1)
			c := "CNRY" + tag
			l := newGrokConfLines(e, id).user(c+"PROMPT").
				tool("call-1", "run_terminal_command", map[string]any{"command": "echo " + c + "TOOLARG"}, map[string]any{"type": "Text", "text": c + "TOOLRES"}).
				reply(c+"REPLY").done(confUUID("grokprompt", tag, 1), 11).
				user(c+"PROMPT2").reply(c+"REPLY2").done(confUUID("grokprompt", tag, 2), 23)
			grokConfSession(e, repo, id, map[string]any{"generated_title": c + "TITLE"}, l.out)
			return confSession{id: id, prompt: []string{c + "PROMPT", c + "REPLY", c + "PROMPT2", c + "REPLY2", c + "TITLE"}, tool: []string{c + "TOOLARG", c + "TOOLRES"}, tokens: []int64{11, 23}}
		},
		fork: func(e *confEnv, tag string) confFork {
			orig, fork := confUUID("grok", tag, 1), confUUID("grok", tag, 2)
			c := "CNRY" + tag
			parent := newGrokConfLines(e, orig).user(c+"PREPROMPT").reply(c+"PREREPLY").done(confUUID("grokprompt", tag, 1), 5)
			grokConfSession(e, e.repoA, orig, map[string]any{"generated_title": c + "TITLEPRE"}, parent.out)
			forkedAt := parent.at.Add(time.Second)
			l := &grokConfLines{id: fork, at: forkedAt, out: append([]string(nil), parent.out...)}
			l.user(c+"POSTPROMPT").reply(c+"POSTREPLY").done(confUUID("grokprompt", tag, 2), 17)
			grokConfSession(e, e.repoA, fork, map[string]any{"generated_title": c + "TITLEPRE", "parent_session_id": orig, "forked_at": forkedAt.Format(time.RFC3339Nano)}, l.out)
			return confFork{origID: orig, forkID: fork, preFork: []string{c + "PREPROMPT", c + "PREREPLY"}, preTitle: c + "TITLEPRE", postFork: []string{c + "POSTPROMPT", c + "POSTREPLY"}, postTokens: []int64{17}}
		},
		subagent: func(e *confEnv, tag string) confSubagent {
			parent, child := confUUID("grok", tag, 1), confUUID("grok", tag, 2)
			c := "CNRY" + tag
			l := newGrokConfLines(e, parent).user(c+"PARENT").
				tool("call-s", "spawn_subagent", map[string]any{"prompt": c + "BRIEF"}, map[string]any{"type": "Text", "text": "Subagent started in background.\nsubagent_id: " + child + "\n"}).
				add(map[string]any{"sessionUpdate": "subagent_spawned", "child_session_id": child, "subagent_type": "general-purpose"}).
				done(confUUID("grokprompt", tag, 1), 5)
			dir := grokConfSession(e, e.repoA, parent, nil, l.out)
			meta, _ := json.Marshal(map[string]any{"subagent_id": child, "parent_session_id": parent, "child_session_id": child, "subagent_type": "general-purpose",
				"status": "completed", "started_at": e.now.Add(-30 * time.Hour).Format(time.RFC3339Nano)})
			e.write(filepath.Join(dir, "subagents", child, "meta.json"), string(meta))
			cl := newGrokConfLines(e, child).user(c+"BRIEF").reply(c+"CHILD").done(confUUID("grokprompt", tag, 2), 9)
			grokConfSession(e, e.repoA, child, map[string]any{"session_kind": "subagent", "agent_name": "general-purpose"}, cl.out)
			return confSubagent{parentID: parent, childID: child, parentPrompt: c + "PARENT", brief: c + "BRIEF", child: c + "CHILD", parentTokens: []int64{5}, childTokens: 9}
		},
		edits: func(e *confEnv, tag string, targets []string) string {
			id := confUUID("grok", tag, 1)
			l := newGrokConfLines(e, id).user("CNRY" + tag + "PROMPT")
			for i, target := range targets {
				l.tool("call-w"+strconv.Itoa(i), "write", map[string]any{"file_path": target, "content": "package x\n"}, map[string]any{"type": "Write", "path": target})
			}
			l.done(confUUID("grokprompt", tag, 1), 3)
			grokConfSession(e, e.repoA, id, nil, l.out)
			return id
		},
	}
}

func openCodeConformanceCaps() conformanceCaps {
	return conformanceCaps{
		signals:         []string{sigNativeTraces, sigNativeLogs, sigSupplemental},
		exactPass1Count: true,
		sessionKeys:     []string{semconv.SessionIDKey},
		fork:            true,
		forkTitle:       true,
		subagent:        true,
		parentPresent:   true,
		parentLinkKey:   "opencode.parent_session.id",
		filesTouched:    true,
		multiCwd:        true,
	}
}

func openCodeConformanceCalls() modelCallSpec {
	chat := func(sp *tracepb.Span) bool {
		op, _ := confAttr(sp.GetAttributes(), "gen_ai.operation.name")
		return op == "chat"
	}
	return spanCallSpec("opencode chat span by (session.id, opencode.call.id)", chat, "opencode.call.id")
}
