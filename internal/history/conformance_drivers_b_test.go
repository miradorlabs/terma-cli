package history

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func piConfCanary(tag string) func(string) string {
	return func(s string) string { return "CNRY" + tag + s }
}

func piConfChat(sp *tracepb.Span) bool { return strings.HasPrefix(sp.GetName(), "chat") }

func copilotConfID(tag string) string {
	return fmt.Sprintf("c0c0c0c0-0000-4000-8000-%012x", []byte(tag))
}

func copilotConfRepo(e *confEnv, repo string) string {
	switch repo {
	case e.repoA:
		return "org-a/app"
	case e.repoB:
		return "org-b/secret"
	}
	return "org-c/uncollected"
}

func copilotConfTurn(j *copilotJournal, id, inter, prompt, reply string, out int64) *copilotJournal {
	call := inter + "-call"
	j.ev("user.message", map[string]any{"content": prompt, "messageId": inter + "-msg", "interactionId": inter})
	j.ev("assistant.turn_start", map[string]any{"interactionId": inter})
	j.ev("session.usage_record", map[string]any{"apiCallIdFromUsageId": true, "usage": map[string]any{"accounting": map[string]any{"sourceSessionId": id, "sequence": len(j.lines), "usageId": call},
		"model": "claude-sonnet-4", "initiator": "user", "inputTokens": 10, "outputTokens": out, "duration": 5}})
	return j.ev("assistant.message", map[string]any{"messageId": call, "originatingMessageId": inter + "-msg", "model": "claude-sonnet-4", "content": reply, "interactionId": inter, "apiCallId": call})
}

func copilotConfStart(e *confEnv, id, repo string) *copilotJournal {
	return copilotStart(id, repo).git(repo, copilotConfRepo(e, repo), "github.com")
}

func copilotConfWrite(e *confEnv, id string, j *copilotJournal, ws map[string]any) {
	copilotSession(e.t, filepath.Join(e.home, ".copilot"), id, j, ws, e.now.Add(-24*time.Hour))
}

func copilotConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps: conformanceCaps{
			signals:         []string{sigNativeTraces, sigSupplemental},
			exactPass1Count: true,
			sessionKeys:     []string{"gen_ai.conversation.id", semconv.SessionIDKey},
			fork:            true,
			forkTitle:       true,
			subagent:        true,
			filesTouched:    true,
			multiCwd:        true,
		},
		calls: spanCallSpec("chat span by (trace_id, span_id)", piConfChat, ""),
		session: func(e *confEnv, tag, repo string) confSession {
			c := piConfCanary(tag)
			id := copilotConfID(tag)
			j := copilotConfStart(e, id, repo)
			copilotConfTurn(j, id, "i1", c("PROMPTONE"), c("REPLYONE"), 11)
			j.tool("t1", "bash", map[string]any{"command": c("TOOLARG")}, map[string]any{"success": true, "result": map[string]any{"content": c("TOOLRES")}})
			copilotConfTurn(j, id, "i2", c("PROMPTTWO"), c("REPLYTWO"), 13)
			copilotConfWrite(e, id, j, map[string]any{"cwd": repo, "name": c("TITLE")})
			return confSession{id: id, prompt: []string{c("PROMPTONE"), c("REPLYONE"), c("PROMPTTWO"), c("REPLYTWO"), c("TITLE")},
				tool: []string{c("TOOLARG"), c("TOOLRES")}, tokens: []int64{11, 13}}
		},
		fork: func(e *confEnv, tag string) confFork {
			c := piConfCanary(tag)
			orig, fork := copilotConfID(tag+"o"), copilotConfID(tag+"f")
			pre := func(j *copilotJournal) *copilotJournal {
				copilotConfTurn(j, orig, "pre", c("PREPROMPT"), c("PREREPLY"), 5)
				return j.tool("pt", "bash", map[string]any{"command": c("PRETOOLARG")}, map[string]any{"success": true, "result": map[string]any{"content": c("PRETOOLRES")}})
			}
			copilotConfWrite(e, orig, pre(copilotConfStart(e, orig, e.repoA)), map[string]any{"cwd": e.repoA, "name": c("PRETITLE")})
			j := pre(copilotConfStart(e, fork, e.repoA))
			j.ev("session.info", map[string]any{"infoType": "fork", "message": "Forked from " + confJSON(c("PRETITLE")) + " (" + orig + ") as " + confJSON(c("PRETITLE")+" (fork)") + " (" + fork + ")."})
			copilotConfTurn(j, fork, "post", c("POSTPROMPT"), c("POSTREPLY"), 17)
			copilotConfWrite(e, fork, j, map[string]any{"cwd": e.repoA, "name": c("PRETITLE") + " (fork)"})
			return confFork{origID: orig, forkID: fork, preFork: []string{c("PREPROMPT"), c("PREREPLY"), c("PRETOOLARG"), c("PRETOOLRES")}, preTitle: c("PRETITLE"),
				postFork: []string{c("POSTPROMPT"), c("POSTREPLY")}, postTokens: []int64{17}}
		},
		subagent: func(e *confEnv, tag string) confSubagent {
			c := piConfCanary(tag)
			id := copilotConfID(tag)
			j := copilotConfStart(e, id, e.repoA)
			j.ev("user.message", map[string]any{"content": c("PARENTPROMPT"), "messageId": "p-msg", "interactionId": "p"})
			j.ev("assistant.turn_start", map[string]any{"interactionId": "p"})
			j.ev("session.usage_record", map[string]any{"apiCallIdFromUsageId": true, "usage": map[string]any{"accounting": map[string]any{"sourceSessionId": id, "sequence": len(j.lines), "usageId": "p-call"},
				"model": "claude-sonnet-4", "initiator": "user", "inputTokens": 10, "outputTokens": 3, "duration": 5}})
			j.ev("assistant.message", map[string]any{"messageId": "p-call", "originatingMessageId": "p-msg", "model": "claude-sonnet-4", "content": "", "interactionId": "p", "apiCallId": "p-call",
				"toolRequests": []map[string]any{{"toolCallId": "task-1", "name": "task", "arguments": map[string]any{"prompt": c("BRIEF")}}}})
			j.ev("tool.execution_start", map[string]any{"toolCallId": "task-1", "toolName": "task", "arguments": map[string]any{"prompt": c("BRIEF")}})
			j.ev("subagent.started", map[string]any{"toolCallId": "task-1", "agentName": "general-purpose", "agentType": "general-purpose"}, "agent-1")
			j.ev("user.message", map[string]any{"content": c("BRIEF"), "messageId": "s-msg"}, "agent-1")
			j.ev("session.usage_record", map[string]any{"apiCallIdFromUsageId": true, "usage": map[string]any{"accounting": map[string]any{"sourceSessionId": id, "sequence": len(j.lines), "usageId": "s-call"},
				"model": "claude-sonnet-4", "initiator": "sub-agent", "inputTokens": 10, "outputTokens": 7, "duration": 5}}, "agent-1")
			j.ev("assistant.message", map[string]any{"messageId": "s-call", "model": "claude-sonnet-4", "content": c("CHILD"), "apiCallId": "s-call"}, "agent-1")
			j.ev("subagent.completed", map[string]any{"toolCallId": "task-1", "agentName": "general-purpose", "agentType": "general-purpose"}, "agent-1")
			j.ev("tool.execution_complete", map[string]any{"toolCallId": "task-1", "success": true, "result": map[string]any{"content": "done"}})
			copilotConfWrite(e, id, j, map[string]any{"cwd": e.repoA})
			return confSubagent{parentID: id, childID: id, parentPrompt: c("PARENTPROMPT"), brief: c("BRIEF"), child: c("CHILD"), parentTokens: []int64{3}, childTokens: 7, childMarkKey: "github.copilot.initiator", childMarkValue: "sub-agent"}
		},
		split: func(e *confEnv, tag string) confSplit {
			c := piConfCanary(tag)
			id := copilotConfID(tag)
			j := copilotConfStart(e, id, e.repoA)
			copilotConfTurn(j, id, "i1", c("PROMPTA"), c("REPLYA"), 11)
			j.tool("done", "bash", map[string]any{"command": c("DONEARG")}, map[string]any{"success": true, "result": map[string]any{"content": c("DONERES")}})
			j.ev("tool.execution_start", map[string]any{"toolCallId": "split", "toolName": "bash", "arguments": map[string]any{"command": c("SPLITARG")}})
			j.git(e.repoB, copilotConfRepo(e, e.repoB), "github.com")
			copilotConfTurn(j, id, "i2", c("PROMPTB"), c("REPLYB"), 13)
			j.ev("tool.execution_complete", map[string]any{"toolCallId": "split", "success": true, "result": map[string]any{"content": c("SPLITRES")}})
			copilotConfWrite(e, id, j, map[string]any{"cwd": e.repoB})
			return confSplit{id: id, inA: []string{c("PROMPTA"), c("REPLYA"), c("DONEARG"), c("DONERES"), c("SPLITARG"), c("SPLITRES")}, inB: []string{c("PROMPTB"), c("REPLYB")}, tokensA: []int64{11}, tokensB: []int64{13}}
		},
		edits: func(e *confEnv, tag string, targets []string) string {
			id := copilotConfID(tag)
			j := copilotConfStart(e, id, e.repoA)
			copilotConfTurn(j, id, "i1", "edit files", "ok", 3)
			for i, t := range targets {
				j.tool(fmt.Sprintf("e%d", i), "edit", map[string]any{"path": t, "old_str": "a", "new_str": "b"}, map[string]any{"success": true})
			}
			copilotConfWrite(e, id, j, map[string]any{"cwd": e.repoA})
			return id
		},
	}
}

func ompConfDir(e *confEnv) string {
	return filepath.Join(e.home, ".omp", "agent", "sessions", "--conf--")
}

func ompConfPath(e *confEnv, id string) string {
	return filepath.Join(ompConfDir(e), "2026-11-27T10-00-00-000Z_"+id+".jsonl")
}

func ompConfHeader(id, ts, cwd string, extra map[string]any) string {
	m := map[string]any{"type": "session", "version": 3, "id": id, "timestamp": ts, "cwd": cwd}
	for k, v := range extra {
		m[k] = v
	}
	return confJSON(m)
}

func ompConfUser(id, ts, text string) string {
	return confJSON(map[string]any{"type": "message", "id": id, "timestamp": ts, "message": map[string]any{"role": "user", "content": text}})
}

func ompConfAssistant(id, ts, resp string, out int64, text string, calls ...map[string]any) string {
	content := []map[string]any{}
	if text != "" {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	content = append(content, calls...)
	msg := map[string]any{"role": "assistant", "provider": "anthropic", "model": "m", "stopReason": "stop", "usage": map[string]any{"input": 1, "output": out}, "content": content}
	if len(calls) > 0 {
		msg["stopReason"] = "toolUse"
	}
	if resp != "" {
		msg["responseId"] = resp
	}
	return confJSON(map[string]any{"type": "message", "id": id, "timestamp": ts, "message": msg})
}

func ompConfCall(id, name string, args any) map[string]any {
	return map[string]any{"type": "toolCall", "id": id, "name": name, "arguments": args}
}

func ompConfResult(id, ts, call, name, text string) string {
	return confJSON(map[string]any{"type": "message", "id": id, "timestamp": ts,
		"message": map[string]any{"role": "toolResult", "toolCallId": call, "toolName": name, "content": []map[string]any{{"type": "text", "text": text}}, "isError": false}})
}

func ompConfWrite(e *confEnv, path string, lines ...string) {
	e.write(path, strings.Join(lines, "\n")+"\n")
}

func ompConfID(tag string) string { return "omp-conf-" + strings.ToLower(tag) }

func ompConfCalls() modelCallSpec {
	return modelCallSpec{what: "chat span by (session.id, gen_ai.response.id || trace_id:span_id)", calls: func(u *confCapture, sessionOf func(res, attrs []*commonpb.KeyValue) string) ([]confCall, []string) {
		var calls []confCall
		for _, r := range u.records() {
			if r.span == nil || !piConfChat(r.span) {
				continue
			}
			sid := sessionOf(r.res, r.attrs)
			id, _ := confAttr(r.attrs, "gen_ai.response.id")
			if id == "" && len(r.span.GetTraceId()) > 0 && len(r.span.GetSpanId()) > 0 {
				id = string(r.span.GetTraceId()) + ":" + string(r.span.GetSpanId())
			}
			tok, _ := confAttr(r.attrs, semconv.GenAIUsageOutputTokensKey)
			n, _ := json.Number(tok).Int64()
			key := ""
			if sid != "" && id != "" {
				key = sid + "|" + id
			}
			calls = append(calls, confCall{session: sid, project: r.project, key: key, tokens: n})
		}
		return calls, nil
	}}
}

func ompConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps: conformanceCaps{
			signals:       []string{sigNativeTraces, sigSupplemental},
			sessionKeys:   []string{semconv.SessionIDKey, "gen_ai.conversation.id"},
			fork:          true,
			subagent:      true,
			parentLinkKey: semconv.TermaSessionParentIDKey,
			filesTouched:  true,
			companionCwd:  true,
		},
		calls: ompConfCalls(),
		session: func(e *confEnv, tag, repo string) confSession {
			c := piConfCanary(tag)
			id := ompConfID(tag)
			ompConfWrite(e, ompConfPath(e, id),
				confJSON(map[string]any{"type": "title", "title": c("TITLE"), "updatedAt": "2026-11-27T10:00:30Z"}),
				ompConfHeader(id, "2026-11-27T10:00:00Z", repo, nil),
				`{"type":"model_change","id":"m1","model":"anthropic/m"}`,
				ompConfUser("u1", "2026-11-27T10:00:01Z", c("PROMPTONE")),
				ompConfAssistant("a1", "2026-11-27T10:00:02Z", "resp-1", 11, c("REPLYONE"), ompConfCall("call1", "bash", map[string]any{"command": c("TOOLARG")})),
				ompConfResult("tr1", "2026-11-27T10:00:03Z", "call1", "bash", c("TOOLRES")),
				ompConfAssistant("a2", "2026-11-27T10:00:04Z", "resp-2", 13, c("REPLYTWO")),
				ompConfUser("u2", "2026-11-27T10:00:05Z", c("PROMPTTWO")),
				ompConfAssistant("a3", "2026-11-27T10:00:06Z", "", 17, c("REPLYTHREE")),
			)
			return confSession{id: id, prompt: []string{c("PROMPTONE"), c("REPLYONE"), c("REPLYTWO"), c("PROMPTTWO"), c("REPLYTHREE"), c("TITLE")},
				tool: []string{c("TOOLARG"), c("TOOLRES")}, tokens: []int64{11, 13, 17}}
		},
		fork: func(e *confEnv, tag string) confFork {
			c := piConfCanary(tag)
			orig, fork := ompConfID(tag+"o"), ompConfID(tag+"f")
			parentPath := ompConfPath(e, orig)
			title := confJSON(map[string]any{"type": "title", "title": c("PRETITLE"), "updatedAt": "2026-11-27T10:00:00.500Z"})
			copied := []string{
				ompConfUser("u1", "2026-11-27T10:00:01Z", c("PREPROMPT")),
				ompConfAssistant("a1", "2026-11-27T10:00:02Z", "resp-pre", 5, c("PREREPLY"), ompConfCall("pc1", "bash", map[string]any{"command": c("PRETOOLARG")})),
				ompConfResult("tr1", "2026-11-27T10:00:03Z", "pc1", "bash", c("PRETOOLRES")),
			}
			ompConfWrite(e, parentPath, append([]string{title, ompConfHeader(orig, "2026-11-27T10:00:00Z", e.repoA, nil)}, copied...)...)
			lines := append([]string{title, ompConfHeader(fork, "2026-11-27T11:00:00Z", e.repoA, map[string]any{"parentSession": parentPath, "title": c("HEADERTITLE")})}, copied...)
			lines = append(lines,
				ompConfUser("u2", "2026-11-27T11:00:01Z", c("POSTPROMPT")),
				ompConfAssistant("a2", "2026-11-27T11:00:02Z", "resp-post", 23, c("POSTREPLY")))
			ompConfWrite(e, ompConfPath(e, fork), lines...)
			return confFork{origID: orig, forkID: fork, preFork: []string{c("PREPROMPT"), c("PREREPLY"), c("PRETOOLARG"), c("PRETOOLRES")}, preTitle: c("PRETITLE"),
				postFork: []string{c("POSTPROMPT"), c("POSTREPLY")}, postTokens: []int64{23}}
		},
		subagent: func(e *confEnv, tag string) confSubagent {
			c := piConfCanary(tag)
			parent, child := ompConfID(tag+"p"), ompConfID(tag+"c")
			ompConfSubagent(e, parent, child, e.repoA, e.repoA, c("PARENTPROMPT"), c("PARENTREPLY"), c("BRIEF"), c("BRIEF"), c("CHILD"), "", "")
			return confSubagent{parentID: parent, childID: child, parentPrompt: c("PARENTPROMPT"), brief: c("BRIEF"), child: c("CHILD"), parentTokens: []int64{3, 4}, childTokens: 7}
		},
		split: func(e *confEnv, tag string) confSplit {
			c := piConfCanary(tag)
			parent, child := ompConfID(tag+"p"), ompConfID(tag+"c")
			ompConfSubagent(e, parent, child, e.repoA, e.repoB, c("PROMPTA"), c("REPLYA"), c("BRIEFA"), c("PROMPTB"), c("REPLYB"), c("CHILDARG"), c("CHILDRES"))
			return confSplit{id: parent, inA: []string{c("PROMPTA"), c("REPLYA"), c("BRIEFA")}, inB: []string{c("PROMPTB"), c("REPLYB"), c("CHILDARG"), c("CHILDRES")}, tokensA: []int64{3, 4}, tokensB: []int64{6, 7}}
		},
		edits: func(e *confEnv, tag string, targets []string) string {
			id := ompConfID(tag)
			targets = append(targets, "file://"+filepath.ToSlash(filepath.Join(e.repoB, "secret.go")))
			var calls []map[string]any
			lines := []string{ompConfHeader(id, "2026-11-27T10:00:00Z", e.repoA, nil), ompConfUser("u1", "2026-11-27T10:00:01Z", "edit files")}
			for i, t := range targets {
				calls = append(calls, ompConfCall(fmt.Sprintf("w%d", i), "write", map[string]any{"path": t, "content": "x"}))
			}
			lines = append(lines, ompConfAssistant("a1", "2026-11-27T10:00:02Z", "resp-1", 3, "", calls...))
			for i := range targets {
				lines = append(lines, ompConfResult(fmt.Sprintf("tr%d", i), "2026-11-27T10:00:03Z", fmt.Sprintf("w%d", i), "write", "ok"))
			}
			ompConfWrite(e, ompConfPath(e, id), lines...)
			return id
		},
	}
}

func ompConfSubagent(e *confEnv, parent, child, parentCwd, childCwd, parentPrompt, parentReply, brief, childPrompt, childReply, childArg, childRes string) {
	parentPath := ompConfPath(e, parent)
	ompConfWrite(e, parentPath,
		ompConfHeader(parent, "2026-11-27T10:00:00Z", parentCwd, nil),
		ompConfUser("u1", "2026-11-27T10:00:01Z", parentPrompt),
		ompConfAssistant("a1", "2026-11-27T10:00:02Z", "resp-p1", 3, parentReply, ompConfCall("task1", "task", map[string]any{"tasks": []map[string]any{{"id": "t1", "assignment": brief}}})),
		ompConfResult("tr1", "2026-11-27T10:00:09Z", "task1", "task", "done"),
		ompConfAssistant("a2", "2026-11-27T10:00:10Z", "resp-p2", 4, "finished"))
	lines := []string{
		ompConfHeader(child, "2026-11-27T10:00:03Z", childCwd, map[string]any{"parentSession": parentPath}),
		ompConfUser("cu1", "2026-11-27T10:00:04Z", childPrompt),
	}
	if childArg != "" {
		lines = append(lines,
			ompConfAssistant("ca1", "2026-11-27T10:00:05Z", "resp-c1", 6, "", ompConfCall("cc1", "bash", map[string]any{"command": childArg})),
			ompConfResult("ctr1", "2026-11-27T10:00:06Z", "cc1", "bash", childRes))
	}
	lines = append(lines, ompConfAssistant("ca2", "2026-11-27T10:00:07Z", "resp-c2", 7, childReply))
	ompConfWrite(e, filepath.Join(strings.TrimSuffix(parentPath, ".jsonl"), "task-1.jsonl"), lines...)
}

func piConfPath(e *confEnv, stamp, id string) string {
	return filepath.Join(e.home, ".pi", "agent", "sessions", "--conf--", stamp+"_"+id+".jsonl")
}

func piConfHeader(id, ts, cwd, parent string) []string {
	h := map[string]any{"type": "session", "version": 3, "id": id, "timestamp": ts, "cwd": cwd}
	if parent != "" {
		h["parentSession"] = parent
	}
	return []string{confJSON(h), confJSON(map[string]any{"type": "model_change", "id": "m-" + id, "parentId": nil, "timestamp": ts, "provider": "fake", "modelId": "m"})}
}

func piConfEntry(typ, id, parent, ts string, fields map[string]any) string {
	m := map[string]any{"type": typ, "id": id, "parentId": parent, "timestamp": ts}
	for k, v := range fields {
		m[k] = v
	}
	return confJSON(m)
}

func piConfUser(id, parent, ts, text string) string {
	return piConfEntry("message", id, parent, ts, map[string]any{"message": map[string]any{"role": "user", "content": text}})
}

func piConfAssistant(id, parent, ts string, out int64, text string, calls ...map[string]any) string {
	content := []map[string]any{}
	if text != "" {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	content = append(content, calls...)
	stop := "stop"
	if len(calls) > 0 {
		stop = "toolUse"
	}
	return piConfEntry("message", id, parent, ts, map[string]any{"message": map[string]any{"role": "assistant", "content": content, "provider": "fake", "model": "m",
		"usage": map[string]any{"input": 10, "output": out}, "stopReason": stop, "durationMs": 5}})
}

func piConfResult(id, parent, ts, call, name, text string) string {
	return piConfEntry("message", id, parent, ts, map[string]any{"message": map[string]any{"role": "toolResult", "toolCallId": call, "toolName": name, "content": text, "isError": false, "durationMs": 1}})
}

func piConfID(tag string) string { return "pi-conf-" + strings.ToLower(tag) }

func piConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps: conformanceCaps{
			signals:      []string{sigNativeTraces, sigNativeLogs, sigSupplemental},
			sessionKeys:  []string{semconv.SessionIDKey},
			fork:         true,
			forkTitle:    true,
			filesTouched: true,
			touchedAlso:  []string{"https:/example.com/secret.go"},
		},
		calls: spanCallSpec("chat span by (session.id, pi.call.id)", piConfChat, "pi.call.id"),
		session: func(e *confEnv, tag, repo string) confSession {
			c := piConfCanary(tag)
			id := piConfID(tag)
			lines := append(piConfHeader(id, "2026-11-27T10:00:00.000Z", repo, ""),
				piConfEntry("session_info", "si1", "m-"+id, "2026-11-27T10:00:00.500Z", map[string]any{"name": c("TITLE")}),
				piConfUser("u1", "si1", "2026-11-27T10:00:01.000Z", c("PROMPTONE")),
				piConfAssistant("a1", "u1", "2026-11-27T10:00:02.000Z", 11, c("REPLYONE"), ompConfCall("c1", "bash", map[string]any{"command": c("TOOLARG")})),
				piConfResult("t1", "a1", "2026-11-27T10:00:03.000Z", "c1", "bash", c("TOOLRES")),
				piConfAssistant("a2", "t1", "2026-11-27T10:00:04.000Z", 13, c("REPLYTWO"), ompConfCall("c2", "write", map[string]any{"path": filepath.Join(repo, "pi_conf.go"), "content": c("WRITEARG")})),
				piConfResult("t2", "a2", "2026-11-27T10:00:04.500Z", "c2", "write", c("WRITERES")),
				piConfUser("u2", "t2", "2026-11-27T10:00:05.000Z", c("PROMPTTWO")),
				piConfEntry("message", "a3", "u2", "2026-11-27T10:00:06.000Z", map[string]any{"message": map[string]any{"role": "assistant", "content": []any{}, "provider": "fake", "model": "m",
					"usage": map[string]any{"input": 10, "output": 17}, "stopReason": "error", "errorMessage": c("ERRMSG")}}),
				piConfEntry("compaction", "cp1", "a3", "2026-11-27T10:00:07.000Z", map[string]any{"summary": c("COMPACTION"), "tokensBefore": 500, "usage": map[string]any{"input": 400, "output": 19}}),
			)
			e.write(piConfPath(e, "2026-11-27T10-00-00-000Z", id), strings.Join(lines, "\n")+"\n")
			return confSession{id: id, prompt: []string{c("TITLE"), c("PROMPTONE"), c("REPLYONE"), c("REPLYTWO"), c("PROMPTTWO")},
				tool: []string{c("TOOLARG"), c("TOOLRES"), c("WRITEARG"), c("WRITERES")}, fullOnly: []string{c("ERRMSG"), c("COMPACTION")}, tokens: []int64{11, 13, 17, 19}}
		},
		fork: func(e *confEnv, tag string) confFork {
			c := piConfCanary(tag)
			orig, fork := piConfID(tag+"o"), piConfID(tag+"f")
			parentPath := piConfPath(e, "2026-11-27T10-00-00-000Z", orig)
			copied := []string{
				piConfEntry("session_info", "si1", "m-"+orig, "2026-11-27T10:00:00.500Z", map[string]any{"name": c("PRETITLE")}),
				piConfUser("u1", "si1", "2026-11-27T10:00:01.000Z", c("PREPROMPT")),
				piConfAssistant("a1", "u1", "2026-11-27T10:00:02.000Z", 5, c("PREREPLY"), ompConfCall("c1", "bash", map[string]any{"command": c("PRETOOLARG")})),
				piConfResult("t1", "a1", "2026-11-27T10:00:03.000Z", "c1", "bash", c("PRETOOLRES")),
			}
			e.write(parentPath, strings.Join(append(piConfHeader(orig, "2026-11-27T10:00:00.000Z", e.repoA, ""), copied...), "\n")+"\n")
			lines := append(piConfHeader(fork, "2026-11-27T11:00:00.000Z", e.repoA, parentPath), copied...)
			lines = append(lines,
				piConfEntry("session_info", "si2", "t1", "2026-11-27T11:00:00.500Z", map[string]any{"name": c("POSTTITLE")}),
				piConfUser("u2", "si2", "2026-11-27T11:00:01.000Z", c("POSTPROMPT")),
				piConfAssistant("a2", "u2", "2026-11-27T11:00:02.000Z", 23, c("POSTREPLY")))
			e.write(piConfPath(e, "2026-11-27T11-00-00-000Z", fork), strings.Join(lines, "\n")+"\n")
			return confFork{origID: orig, forkID: fork, preFork: []string{c("PREPROMPT"), c("PREREPLY"), c("PRETOOLARG"), c("PRETOOLRES")}, preTitle: c("PRETITLE"),
				postFork: []string{c("POSTTITLE"), c("POSTPROMPT"), c("POSTREPLY")}, postTokens: []int64{23}}
		},
		edits: func(e *confEnv, tag string, targets []string) string {
			id := piConfID(tag)
			targets = append(targets, "file://"+filepath.ToSlash(filepath.Join(e.repoB, "secret.go")))
			var calls []map[string]any
			for i, t := range targets {
				calls = append(calls, ompConfCall(fmt.Sprintf("w%d", i), "write", map[string]any{"path": t, "content": "x"}))
			}
			lines := append(piConfHeader(id, "2026-11-27T10:00:00.000Z", e.repoA, ""),
				piConfUser("u1", "m-"+id, "2026-11-27T10:00:01.000Z", "edit files"),
				piConfAssistant("a1", "u1", "2026-11-27T10:00:02.000Z", 3, "", calls...))
			parent := "a1"
			for i := range targets {
				rid := fmt.Sprintf("t%d", i)
				lines = append(lines, piConfResult(rid, parent, "2026-11-27T10:00:03.000Z", fmt.Sprintf("w%d", i), "write", "ok"))
				parent = rid
			}
			e.write(piConfPath(e, "2026-11-27T10-00-00-000Z", id), strings.Join(lines, "\n")+"\n")
			return id
		},
	}
}

type museConfLog struct {
	tag, sid string
	seq      int
	lines    []string
}

type museConfCall struct {
	id, name, result string
	args             map[string]any
}

func museConfID(tag string) string {
	return fmt.Sprintf("0199c0f0-0000-7000-8000-%012x", []byte(tag))
}

func (m *museConfLog) add(ptype string, payload any) string {
	m.seq++
	id := fmt.Sprintf("evt-%s-%d", strings.ToLower(m.tag), m.seq)
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC).UnixMicro() + int64(m.seq)*1000
	m.lines = append(m.lines, confJSON(map[string]any{"schema_version": 1, "id": id, "stream": map[string]any{"kind": "session", "id": m.sid}, "sequence": m.seq,
		"recorded_at": at, "record_type": "event", "durability": "durable", "causation_id": nil, "payload_type": ptype, "payload_schema_version": 1, "payload": payload}))
	return id
}

func (m *museConfLog) meta(workspace string) {
	m.add("runtime.session.metadata", map[string]any{"kind": "metadata", "record": map[string]any{"build": map[string]any{"semver": "1.4.25"}, "model_id": "muse-spark-1.3", "provider_id": "meta", "workspace_root": workspace}})
}

func (m *museConfLog) run(run string, ev map[string]any) string {
	return m.add("runtime.session", map[string]any{"kind": "run", "run_id": run, "event": ev})
}

func (m *museConfLog) task(run, task, kind string) {
	ev := map[string]any{"kind": kind, "task_id": task}
	if kind == "proposed" {
		ev["task_kind"] = "model.meta.response"
	}
	m.add("runtime.session", map[string]any{"kind": "task", "run_id": run, "task_id": task, "event": ev})
}

func (m *museConfLog) model(run, task, reply string, out int64) {
	m.task(run, task, "proposed")
	m.run(run, map[string]any{"kind": "model_completed", "model": "muse-spark-1.3", "duration_ms": 100, "finish_reason": "stop",
		"usage": map[string]any{"input_tokens": 100, "output_tokens": out, "cache_read_tokens": 0, "reasoning_tokens": 0}})
	m.task(run, task, "completed")
	if reply != "" {
		m.run(run, map[string]any{"kind": "assistant_message_committed", "message_id": task + "-msg", "text": reply})
	}
}

func (m *museConfLog) tools(run, batch string, calls ...museConfCall) {
	var tc, res []map[string]any
	for i, c := range calls {
		tc = append(tc, map[string]any{"args": confJSON(c.args), "call_id": c.id, "id": "fc_" + c.id, "name": c.name})
		res = append(res, map[string]any{"text": c.result, "tool_call_id": c.id, "tool_call_index": i})
	}
	m.run(run, map[string]any{"kind": "assistant_tool_calls_committed", "message_id": batch, "tool_calls": tc})
	for _, c := range calls {
		for _, kind := range []string{"started", "terminal"} {
			rec := map[string]any{"call_id": c.id, "effect_id": c.id + "-e", "kind": kind, "model_call_index": 0}
			if kind == "terminal" {
				rec["outcome"] = map[string]any{"kind": "completed", "output_ref_count": 0}
			}
			m.add("tool_batch.effect."+kind, map[string]any{"kind": "tool_batch_effect", "record": rec, "run_id": ""})
		}
	}
	m.run(run, map[string]any{"kind": "tool_result_batch_committed", "batch_id": batch, "results": res})
}

func museConfDir(e *confEnv, sid string) string {
	return filepath.Join(e.home, ".local", "share", "muse", "sessions", "2026", "11", "27", sid)
}

func (m *museConfLog) write(e *confEnv, path string) {
	e.write(path, strings.Join(m.lines, "\n")+"\n")
}

func museConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps: conformanceCaps{
			signals:         []string{sigSupplemental},
			exactPass1Count: true,
			sessionKeys:     []string{semconv.SessionIDKey},
			subagent:        true,
			parentLinkKey:   semconv.TermaSessionParentIDKey,
			admitPath:       true,
			filesTouched:    true,
			touchedAlso:     []string{"https:/example.com/secret.go"},
		},
		calls: logCallSpec("terma.model_call by (session.id, terma.model_call.id)", semconv.TermaModelCallEvent, semconv.GenAIUsageOutputTokensKey, semconv.TermaModelCallIDKey),
		session: func(e *confEnv, tag, repo string) confSession {
			c := piConfCanary(tag)
			sid := museConfID(tag)
			file := filepath.Join(repo, "muse_conf.go")
			e.write(file, "package conf\n")
			m := &museConfLog{tag: tag, sid: sid}
			m.meta(repo)
			m.run("r1", map[string]any{"kind": "started", "prompt": c("PROMPTONE")})
			m.model("r1", "m1", c("REPLYONE"), 11)
			m.tools("r1", "b1", museConfCall{id: "call_1", name: "read_file", args: map[string]any{"path": file, "note": c("TOOLARG")}, result: c("TOOLRES")})
			m.run("r1", map[string]any{"kind": "terminal", "terminal": "completed"})
			m.run("r2", map[string]any{"kind": "started", "prompt": c("PROMPTTWO")})
			m.model("r2", "m2", c("REPLYTWO"), 13)
			m.run("r2", map[string]any{"kind": "terminal", "terminal": "completed"})
			m.write(e, filepath.Join(museConfDir(e, sid), "session.jsonl"))
			return confSession{id: sid, prompt: []string{c("PROMPTONE"), c("REPLYONE"), c("PROMPTTWO"), c("REPLYTWO")}, tool: []string{c("TOOLARG"), c("TOOLRES")}, tokens: []int64{11, 13}}
		},
		paths: func(e *confEnv, tag string, batches [][]string) confPaths {
			c := piConfCanary(tag)
			sid := museConfID(tag)
			m := &museConfLog{tag: tag, sid: sid}
			m.meta(e.repoA)
			m.run("r1", map[string]any{"kind": "started", "prompt": "read the files"})
			out := confPaths{id: sid}
			for i, batch := range batches {
				var calls []museConfCall
				var args, results []string
				for j, p := range batch {
					arg, res := c(fmt.Sprintf("ARG%dX%d", i, j)), c(fmt.Sprintf("RES%dX%d", i, j))
					calls = append(calls, museConfCall{id: fmt.Sprintf("call_%d_%d", i, j), name: "read_file", args: map[string]any{"path": p, "note": arg}, result: res})
					args, results = append(args, arg), append(results, res)
				}
				m.tools("r1", fmt.Sprintf("b%d", i), calls...)
				out.args, out.results = append(out.args, args), append(out.results, results)
			}
			m.run("r1", map[string]any{"kind": "terminal", "terminal": "completed"})
			m.write(e, filepath.Join(museConfDir(e, sid), "session.jsonl"))
			return out
		},
		subagent: func(e *confEnv, tag string) confSubagent {
			c := piConfCanary(tag)
			parent, child := museConfID(tag+"p"), museConfID(tag+"c")
			m := &museConfLog{tag: tag + "p", sid: parent}
			m.meta(e.repoA)
			m.run("r1", map[string]any{"kind": "started", "prompt": c("PARENTPROMPT")})
			m.model("r1", "m1", "", 3)
			m.tools("r1", "b1", museConfCall{id: "call_wf", name: "workflow", args: map[string]any{"name": c("BRIEF")}, result: `{"status":"scheduled"}`})
			m.add("subagent.control.spawn_accepted", map[string]any{"kind": "subagent_control", "record": map[string]any{"subagent_id": "sub-1", "objective": c("BRIEF"), "agent_path": "main/workflow-agent/1",
				"admitted_execution": map[string]any{"definition": map[string]any{"resolved_id": "workflow-subagent", "source": "built_in"}}}})
			m.add("subagent.control.child_session_bound", map[string]any{"kind": "subagent_control", "record": map[string]any{"child_session_id": child, "kind": "child_session_bound", "schema_version": 1,
				"storage_layout": "nested_session_v1", "subagent_id": "sub-1"}})
			m.run("r1", map[string]any{"kind": "terminal", "terminal": "completed"})
			dir := museConfDir(e, parent)
			m.write(e, filepath.Join(dir, "session.jsonl"))
			ch := &museConfLog{tag: tag + "c", sid: child}
			ch.meta(e.repoA)
			ch.run("cr1", map[string]any{"kind": "started", "prompt": c("BRIEF")})
			ch.model("cr1", "cm1", c("CHILD"), 7)
			ch.run("cr1", map[string]any{"kind": "terminal", "terminal": "completed"})
			ch.write(e, filepath.Join(dir, "subagent", child, "session.jsonl"))
			return confSubagent{parentID: parent, childID: child, parentPrompt: c("PARENTPROMPT"), brief: c("BRIEF"), child: c("CHILD"), parentTokens: []int64{3}, childTokens: 7}
		},
		edits: func(e *confEnv, tag string, targets []string) string {
			sid := museConfID(tag)
			m := &museConfLog{tag: tag, sid: sid}
			m.meta(e.repoA)
			m.run("r1", map[string]any{"kind": "started", "prompt": "edit files"})
			var calls []museConfCall
			for i, t := range targets {
				calls = append(calls, museConfCall{id: fmt.Sprintf("call_w%d", i), name: "write_file", args: map[string]any{"path": t, "content": "x"}, result: "ok"})
			}
			m.tools("r1", "b1", calls...)
			m.run("r1", map[string]any{"kind": "terminal", "terminal": "completed"})
			m.write(e, filepath.Join(museConfDir(e, sid), "session.jsonl"))
			return sid
		},
	}
}
