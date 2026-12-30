package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	openCodePrompt = "Reply exactly TERMA_TELEMETRY_REPLY. TERMA_OPENCODE_PROMPT"
	openCodeScope  = "terma-opencode"
	openCodeWire   = "2"
)

func openCodeAgentRecords(e telemetryEvidence, sid string) int {
	n := 0
	for _, r := range e.logs {
		if r.Resource["service.name"] == "opencode" && (sid == "" || r.Attrs["session.id"] == sid) {
			n++
		}
	}
	for _, s := range e.spans {
		if s.Resource["service.name"] == "opencode" && (sid == "" || s.Attrs["session.id"] == sid) {
			n++
		}
	}
	return n
}

func openCodeSpans(e telemetryEvidence, sid, prefix string) []Span {
	var out []Span
	for _, s := range e.spans {
		if s.Scope == openCodeScope && s.Attrs["session.id"] == sid && strings.HasPrefix(s.Name, prefix) {
			out = append(out, s)
		}
	}
	return out
}

func openCodeCalls(e telemetryEvidence, sid string) []Span {
	return slices.DeleteFunc(openCodeSpans(e, sid, "chat "), func(s Span) bool { return s.Attrs["opencode.call.kind"] != "" })
}

func openCodeRecords(e telemetryEvidence, sid, event string) []LogRecord {
	var out []LogRecord
	for _, r := range e.logs {
		if r.Scope == openCodeScope && r.Attrs["session.id"] == sid && r.Attrs["event.name"] == event {
			out = append(out, r)
		}
	}
	return out
}

func termaDelivered(e telemetryEvidence, name, sid string) []LogRecord {
	var out []LogRecord
	for _, r := range e.logs {
		if fromTerma(r) && r.EventName == name && r.Attrs["session.id"] == sid {
			out = append(out, r)
		}
	}
	return out
}

func describeToolSpans(spans []Span) string {
	var out []string
	for _, s := range spans {
		result := s.Attrs["gen_ai.tool.call.result"]
		if len(result) > 160 {
			result = result[:160]
		}
		out = append(out, fmt.Sprintf("%s status=%q denial=%q exit=%q files=%q result=%q args=%q", s.Name,
			s.Attrs["opencode.tool.status"], s.Attrs["opencode.tool.denial"], s.Attrs["opencode.tool.exit_code"],
			s.Attrs["opencode.tool.files"], result, s.Attrs["gen_ai.tool.call.arguments"]))
	}
	return strings.Join(out, "; ")
}

func describeTermaRecords(e telemetryEvidence) string {
	var out []string
	for _, r := range e.logs {
		if fromTerma(r) {
			out = append(out, r.EventName+"@"+r.Attrs["session.id"])
		}
	}
	return strings.Join(out, ", ")
}

func openCodeLeaks(e telemetryEvidence, markers ...string) []string {
	var out []string
	hit := func(where, v string) {
		for _, m := range markers {
			if strings.Contains(v, m) {
				out = append(out, where)
				return
			}
		}
	}
	for _, s := range e.spans {
		if s.Scope == openCodeScope {
			for k, v := range s.Attrs {
				hit(s.Name+" "+k, v)
			}
		}
	}
	for _, r := range e.logs {
		if r.Scope == openCodeScope {
			for k, v := range r.Attrs {
				hit(r.Attrs["event.name"]+" "+k, v)
			}
			hit(r.Attrs["event.name"]+" body", r.Body)
		}
	}
	return out
}

func waitUntil(timeout time.Duration, ok func() bool) bool {
	for deadline := time.Now().Add(timeout); ; time.Sleep(250 * time.Millisecond) {
		if ok() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

func openCodeRelay(t *testing.T, b Binary, content bool, scripted func(sb *Sandbox) []openCodeStep, opts ...func(sb *Sandbox)) *Sandbox {
	t.Helper()
	track(t)
	return openCodeRelayIn(New(t, Isolated), b, content, scripted, opts...)
}

func openCodeRelayIn(sb *Sandbox, b Binary, content bool, scripted func(sb *Sandbox) []openCodeStep, opts ...func(sb *Sandbox)) *Sandbox {
	t := sb.T
	t.Helper()
	var calls atomic.Int32
	var steps []openCodeStep
	if scripted != nil {
		steps = scripted(sb)
	}
	provider := httptest.NewServer(openCodeScriptedProvider(&calls, steps...))
	t.Cleanup(provider.Close)
	sb.UseOpenCodeProvider(provider.URL)
	for _, o := range opts {
		o(sb)
	}
	sb.UseOpenCode(b)
	sb.UseRelay(RelayOptions{Start: true, Content: content})
	return sb
}

func finishOpenCode(t *testing.T, sb *Sandbox) {
	t.Helper()
	sb.StopRelay()
	c := sb.RelayStats()
	noteRelayStats(t, c)
	failUnclassified(t, c)
	checkOpenCodePromptOrder(t, sb.Receiver.evidence())
	if !waitUntil(10*time.Second, func() bool { return len(sb.termaHookProcesses()) == 0 }) {
		t.Errorf("terma hook processes of the sandbox were left running: %v", sb.termaHookProcesses())
	}
}

func checkOpenCodePromptOrder(t *testing.T, e telemetryEvidence) {
	t.Helper()
	for _, r := range e.logs {
		if r.Scope != openCodeScope || r.Attrs["event.name"] != "opencode.user_prompt" {
			continue
		}
		sid, id := r.Attrs["session.id"], r.Attrs["opencode.message.id"]
		at := time.Unix(0, int64(r.Proto.GetTimeUnixNano()))
		n, first := 0, time.Time{}
		for _, s := range e.spans {
			if s.Scope != openCodeScope || s.Attrs["session.id"] != sid || id == "" {
				continue
			}
			if s.Attrs["opencode.parent_message.id"] != id && s.Attrs["opencode.call.id"] != "title:"+id {
				continue
			}
			start := time.Unix(0, int64(s.Proto.GetStartTimeUnixNano()))
			if n++; first.IsZero() || start.Before(first) {
				first = start
			}
			if start.Before(at) {
				t.Errorf("session %s: %q starts %s before the prompt %s that asked for it", sid, s.Name, at.Sub(start), id)
			}
			if end := time.Unix(0, int64(s.Proto.GetEndTimeUnixNano())); end.Before(start) {
				t.Errorf("session %s: %q ends %s before it starts", sid, s.Name, start.Sub(end))
			}
		}
		if n > 0 {
			t.Logf("session %s prompt %s: stamped %s, its first of %d spans starts %s later", sid, id, at.UTC().Format("15:04:05.000"), n, first.Sub(at).Round(time.Millisecond))
		}
	}
}

func TestRelayOpenCode(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.telemetry")
		for _, content := range []bool{true, false} {
			t.Run(relayMode(content), func(t *testing.T) {
				t.Parallel()
				Proves(t, b.Harness, b.Version, map[bool]string{true: "relay.content_allowed", false: "relay.content_withheld"}[content])
				track(t)
				sb := New(t, Isolated)
				var calls atomic.Int32
				provider := httptest.NewServer(openAIChatProvider(&calls))
				defer provider.Close()
				sb.UseOpenCodeProvider(provider.URL)
				sb.UseOpenCode(b)
				sb.UseRelay(RelayOptions{Start: true, Content: content})
				sid := sb.OpenCodeRun(b, sb.Repo, "", openCodePrompt)
				deadline := time.Now().Add(30 * time.Second)
				for openCodeAgentRecords(sb.Receiver.evidence(), sid) == 0 && time.Now().Before(deadline) {
					time.Sleep(500 * time.Millisecond)
				}
				time.Sleep(3 * time.Second)
				e := sb.Receiver.evidence()
				if openCodeAgentRecords(e, sid) == 0 {
					t.Fatalf("nothing of the opted-in OpenCode session reached upstream: %v", sb.RelayStats())
				}
				var failures contractFailures
				checkOnlyClaimed(&failures, e, sid, sb.ProjectID, "session.id")
				checkExportRequests(&failures, e, "/v1/logs", "/v1/traces")
				for _, f := range failures {
					t.Error(f)
				}
				leaked := leakedFieldsOf(e, "TERMA_OPENCODE_PROMPT", "TERMA_TELEMETRY_REPLY")
				if content && len(leaked) == 0 {
					t.Errorf("content allowed, but the prompt reached upstream nowhere")
				}
				if !content && len(leaked) > 0 {
					t.Errorf("content withheld, but it reached upstream in: %v", leaked)
				}
				if !slices.ContainsFunc(openCodeCalls(e, sid), func(s Span) bool { return s.Attrs["opencode.completion.length"] != "" }) {
					t.Errorf("no model call carried the reply's length")
				}
				finishOpenCode(t, sb)
			})
		}
	})
}

func TestRelayOpenCodeNegative(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.only_opted_in")
		track(t)
		sb := New(t, Isolated)
		var calls atomic.Int32
		provider := httptest.NewServer(openAIChatProvider(&calls))
		defer provider.Close()
		sb.UseOpenCodeProvider(provider.URL)
		sb.UseOpenCode(b)
		sb.UseRelay(RelayOptions{Start: true, Hold: 3 * time.Second, Content: true})
		personal := filepath.Join(sb.Dir, "personal")
		if err := os.MkdirAll(personal, 0o700); err != nil {
			t.Fatal(err)
		}
		stray := sb.OpenCodeRun(b, personal, "", "TERMA_PERSONAL_WORK one")
		sid := sb.OpenCodeRun(b, sb.Repo, "", openCodePrompt)
		time.Sleep(8 * time.Second)
		e := sb.Receiver.evidence()
		if n := openCodeAgentRecords(e, stray); n != 0 {
			t.Errorf("an OpenCode session outside any repository reached upstream: %d records", n)
		}
		if leaked := leakedFieldsOf(e, "TERMA_PERSONAL_WORK"); len(leaked) > 0 {
			t.Errorf("personal work reached upstream: %v", leaked)
		}
		if openCodeAgentRecords(e, sid) == 0 {
			t.Errorf("the opted-in run itself never arrived: %v", sb.RelayStats())
		}
		finishOpenCode(t, sb)
	})
}

func TestOpenCodeToolsAndEdit(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		for _, content := range []bool{true, false} {
			t.Run(relayMode(content), func(t *testing.T) {
				t.Parallel()
				const file = "TERMA_WRITTEN.txt"
				sb := openCodeRelay(t, b, content, func(sb *Sandbox) []openCodeStep {
					return []openCodeStep{
						{calls: []openCodeCall{openCodeCallFor(b, "call_sh", openCodeIntent{shell: "printf TERMA_TELEMETRY_TOOL", description: "scripted"})}},
						{calls: []openCodeCall{openCodeCallFor(b, "call_w", openCodeIntent{writePath: filepath.Join(sb.Repo, file), content: "TERMA_TELEMETRY_TOOL\n"})}},
					}
				})
				sid := sb.OpenCodeRun(b, sb.Repo, "", "Do the task. TERMA_OPENCODE_PROMPT")
				var e telemetryEvidence
				arrived := waitUntil(45*time.Second, func() bool {
					e = sb.Receiver.evidence()
					return len(termaDelivered(e, "terma.files.touched", sid)) > 0 && len(openCodeCalls(e, sid)) >= 3 &&
						len(openCodeSpans(e, sid, "execute_tool ")) >= 2 && len(openCodeRecords(e, sid, "opencode.user_prompt")) > 0
				})
				if !arrived {
					t.Fatalf("the session did not arrive whole: %d calls, %d tool spans, %d prompts, %d touches; relay %v\ntool spans: %s\nterma's records: %s\ndoctor:\n%s",
						len(openCodeCalls(e, sid)), len(openCodeSpans(e, sid, "execute_tool ")), len(openCodeRecords(e, sid, "opencode.user_prompt")),
						len(termaDelivered(e, "terma.files.touched", sid)), sb.RelayStats(), describeToolSpans(openCodeSpans(e, sid, "execute_tool ")), describeTermaRecords(e), sb.doctor())
				}
				ids := map[string]bool{}
				for _, s := range openCodeSpans(e, sid, "chat ") {
					if s.ScopeVersion != openCodeWire || s.Attrs["opencode.call.id"] == "" {
						t.Errorf("%s: scope version %q, call id %q", s.Name, s.ScopeVersion, s.Attrs["opencode.call.id"])
					}
					ids[s.Attrs["opencode.call.id"]] = true
				}
				if len(ids) < 4 {
					t.Errorf("model calls by id: %v, want three of the conversation and the title's", ids)
				}
				var titles []Span
				for _, s := range openCodeSpans(e, sid, "chat ") {
					if s.Attrs["opencode.call.kind"] == "title" {
						titles = append(titles, s)
					}
				}
				if len(titles) != 1 {
					t.Errorf("%d title calls, want one", len(titles))
				}
				for _, s := range titles {
					if tokens := s.Attrs["gen_ai.usage.input_tokens"]; (tokens != "") != openCode2(b) {
						t.Errorf("OpenCode %s's title call has input tokens %q", b.Version, tokens)
					}
				}
				byCall := map[string]Span{}
				for _, s := range openCodeSpans(e, sid, "execute_tool ") {
					id := s.Attrs["gen_ai.tool.call.id"]
					message, provider, _ := strings.Cut(id, ":")
					if !strings.HasPrefix(message, "msg_") || s.Attrs["opencode.tool.status"] != "completed" {
						t.Errorf("%s: call id %q, status %q", s.Name, id, s.Attrs["opencode.tool.status"])
					}
					byCall[provider] = s
				}
				write, ok := byCall["call_w"]
				if _, shell := byCall["call_sh"]; !shell || !ok {
					t.Fatalf("tool spans by the provider's call id: %v", slices.Collect(maps.Keys(byCall)))
				}
				var touched []string
				for _, r := range termaDelivered(e, "terma.files.touched", sid) {
					touched = append(touched, r.Attrs["gen_ai.tool.call.id"])
				}
				if want := []string{write.Attrs["gen_ai.tool.call.id"]}; !slices.Equal(touched, want) {
					t.Errorf("files touched by calls %q, want once by the write's %q", touched, want)
				}
				if !slices.ContainsFunc(openCodeCalls(e, sid), func(s Span) bool { return s.Attrs["opencode.completion.length"] != "" }) {
					t.Errorf("no model call carried the reply's length")
				}
				leaks := openCodeLeaks(e, "TERMA_OPENCODE_PROMPT", "TERMA_TELEMETRY_REPLY", "TERMA_TELEMETRY_TOOL", file)
				if !content && len(leaks) > 0 {
					t.Errorf("content withheld, but it left in: %v", leaks)
				}
				if content && len(leaks) == 0 {
					t.Errorf("content collected, but none of it arrived")
				}
				finishOpenCode(t, sb)
			})
		}
	})
}

func TestOpenCodeResume(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		sb := openCodeRelay(t, b, true, nil)
		sid := sb.OpenCodeRun(b, sb.Repo, "", "TERMA_OPENCODE_PROMPT first")
		if again := sb.OpenCodeRun(b, sb.Repo, sid, "TERMA_OPENCODE_PROMPT second"); again != sid {
			t.Fatalf("the second run continued %s, want %s", again, sid)
		}
		var e telemetryEvidence
		if !waitUntil(45*time.Second, func() bool {
			e = sb.Receiver.evidence()
			return len(openCodeRecords(e, sid, "opencode.user_prompt")) >= 2 && len(openCodeCalls(e, sid)) >= 2
		}) {
			t.Fatalf("the continued session arrived with %d prompts and %d calls; relay %v",
				len(openCodeRecords(e, sid, "opencode.user_prompt")), len(openCodeCalls(e, sid)), sb.RelayStats())
		}
		c := sb.RelayStats()
		for k, v := range c {
			if strings.HasPrefix(k, "dropped.") && v > 0 {
				t.Errorf("the relay dropped %d: %s", v, k)
			}
		}
		finishOpenCode(t, sb)
	})
}

func TestOpenCodeRepeatedToolCallID(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		first := openCodeCallFor(b, "call_0", openCodeIntent{shell: "printf one", description: "first"})
		second := openCodeCallFor(b, "call_0", openCodeIntent{shell: "printf two", description: "second"})
		sb := openCodeRelay(t, b, true, func(*Sandbox) []openCodeStep {
			return []openCodeStep{{calls: []openCodeCall{first}}, {calls: []openCodeCall{second}}}
		})
		sid := sb.OpenCodeRun(b, sb.Repo, "", "Run both. TERMA_OPENCODE_PROMPT")
		var spans []Span
		waitUntil(45*time.Second, func() bool {
			spans = openCodeSpans(sb.Receiver.evidence(), sid, "execute_tool "+first.name)
			return len(spans) >= 2
		})
		ids := map[string]bool{}
		for _, s := range spans {
			id := s.Attrs["gen_ai.tool.call.id"]
			if !strings.HasSuffix(id, ":call_0") {
				t.Errorf("tool call id %q does not end in the provider's", id)
			}
			ids[id] = true
		}
		if len(spans) != 2 || len(ids) != 2 {
			t.Errorf("%d %s spans with %d ids, want two of each: %v", len(spans), first.name, len(ids), ids)
		}
		finishOpenCode(t, sb)
	})
}

func TestOpenCodeMCP(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		const server = "termaecho"
		call := openCodeCallFor(b, "call_mcp", openCodeIntent{mcpServer: server, mcpTool: "echo", mcpArgs: map[string]any{"text": "TERMA_MCP_CANARY"}})
		sb := openCodeRelay(t, b, true, func(*Sandbox) []openCodeStep {
			return []openCodeStep{{calls: []openCodeCall{call}}}
		}, func(sb *Sandbox) { sb.UseOpenCodeMCP(server) })
		sid := sb.OpenCodeRun(b, sb.Repo, "", "Echo it. TERMA_OPENCODE_PROMPT")
		want := 1
		if openCode2(b) && !versionLess(b.Version, "2.4.1") {
			want = 2
		}
		var spans []Span
		waitUntil(45*time.Second, func() bool {
			spans = openCodeSpans(sb.Receiver.evidence(), sid, "execute_tool ")
			return len(spans) >= want
		})
		byName := map[string]Span{}
		for _, s := range spans {
			byName[s.Attrs["gen_ai.tool.name"]] = s
		}
		if len(spans) != want || len(byName) != want {
			t.Fatalf("tool spans %v, want %d; relay %v", slices.Collect(maps.Keys(byName)), want, sb.RelayStats())
		}
		if openCode2(b) {
			execute, ok := byName["execute"]
			if !ok || execute.Attrs["opencode.mcp.server"] != "" || execute.Attrs["opencode.tool.status"] != "completed" {
				t.Errorf("the execute call: %v", execute.Attrs)
			}
			t.Logf("execute's result on %s: %s", b.Version, execute.Attrs["gen_ai.tool.call.result"])
			if want == 1 {
				finishOpenCode(t, sb)
				return
			}
		}
		mcp, ok := byName[server+"_echo"]
		if !ok {
			t.Fatalf("no span of the MCP call: %v", slices.Collect(maps.Keys(byName)))
		}
		a := mcp.Attrs
		if a["opencode.mcp.server"] != server || a["opencode.mcp.tool"] != "echo" || a["opencode.tool.status"] != "completed" {
			t.Errorf("the MCP call: server %q, tool %q, status %q", a["opencode.mcp.server"], a["opencode.mcp.tool"], a["opencode.tool.status"])
		}
		if !strings.Contains(a["gen_ai.tool.call.result"], "echo: TERMA_MCP_CANARY") {
			t.Errorf("the MCP call's result is %q", a["gen_ai.tool.call.result"])
		}
		finishOpenCode(t, sb)
	})
}

func TestOpenCodeSubagent(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		launch := openCodeCallFor(b, "call_task", openCodeIntent{subagent: "Reply exactly TERMA_TELEMETRY_REPLY. TERMA_OPENCODE_PROMPT", description: "scripted child"})
		sb := openCodeRelay(t, b, false, func(*Sandbox) []openCodeStep {
			return []openCodeStep{{calls: []openCodeCall{launch}}}
		})
		sid := sb.OpenCodeRun(b, sb.Repo, "", "Delegate it. TERMA_OPENCODE_PROMPT")
		var e telemetryEvidence
		var child string
		waitUntil(45*time.Second, func() bool {
			e = sb.Receiver.evidence()
			for _, s := range openCodeSpans(e, sid, "execute_tool "+launch.name) {
				child = s.Attrs["opencode.tool.subagent_session.id"]
			}
			return child != "" && len(openCodeCalls(e, child)) > 0 && len(termaDelivered(e, "terma.session.start", child)) > 0
		})
		if child == "" {
			t.Fatalf("no %s span named its subagent; relay %v", launch.name, sb.RelayStats())
		}
		calls := openCodeCalls(e, child)
		if len(calls) == 0 {
			t.Fatalf("nothing of subagent %s arrived", child)
		}
		for _, s := range openCodeSpans(e, child, "") {
			if s.Attrs["opencode.parent_session.id"] != sid {
				t.Errorf("the subagent's %s names parent %q, want %s", s.Name, s.Attrs["opencode.parent_session.id"], sid)
			}
		}
		for _, r := range e.logs {
			if r.Scope == openCodeScope && r.Attrs["session.id"] == child && r.Attrs["opencode.parent_session.id"] != sid {
				t.Errorf("the subagent's %s names parent %q, want %s", r.Attrs["event.name"], r.Attrs["opencode.parent_session.id"], sid)
			}
		}
		starts := termaDelivered(e, "terma.session.start", child)
		if len(starts) == 0 {
			t.Errorf("no terma.session.start of the subagent arrived")
		}
		for _, r := range starts {
			if r.Attrs["terma.session.parent.id"] != sid {
				t.Errorf("the subagent's terma.session.start names parent %q, want %s: %v", r.Attrs["terma.session.parent.id"], sid, r.Attrs)
			}
		}
		if !slices.ContainsFunc(calls, func(s Span) bool { return s.Attrs["opencode.completion.length"] != "" }) {
			t.Errorf("the subagent's reply arrived with no length")
		}
		if leaks := openCodeLeaks(e, "TERMA_OPENCODE_PROMPT", "TERMA_TELEMETRY_REPLY"); len(leaks) > 0 {
			t.Errorf("content withheld, but it left in: %v", leaks)
		}
		finishOpenCode(t, sb)
	})
}

func TestOpenCodeTermaOffPath(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		sb := openCodeRelay(t, b, true, nil)
		var path []string
		for _, kv := range sb.termaEnv() {
			if v, ok := strings.CutPrefix(kv, "PATH="); ok {
				for dir := range strings.SplitSeq(v, string(os.PathListSeparator)) {
					if _, err := os.Stat(filepath.Join(dir, "terma")); err != nil && dir != filepath.Dir(sb.Terma) {
						path = append(path, dir)
					}
				}
			}
		}
		sid := sb.OpenCodeRunWith(b, sb.Repo, "", openCodePrompt, []string{"PATH=" + strings.Join(path, string(os.PathListSeparator))})
		var e telemetryEvidence
		if !waitUntil(30*time.Second, func() bool {
			e = sb.Receiver.evidence()
			return len(openCodeCalls(e, sid)) > 0 && len(openCodeRecords(e, sid, "opencode.user_prompt")) > 0
		}) {
			t.Fatalf("a run with no terma on its PATH was not recorded; relay %v", sb.RelayStats())
		}
		var failures contractFailures
		checkOnlyClaimed(&failures, e, sid, sb.ProjectID, "session.id")
		for _, f := range failures {
			t.Error(f)
		}
		finishOpenCode(t, sb)
	})
}

func TestOpenCodeTermaRemoved(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		sb := openCodeRelay(t, b, true, nil)
		plugin := filepath.Join(sb.Home, ".config", "opencode", "plugins", "terma.js")
		src, err := os.ReadFile(plugin)
		if err != nil {
			t.Fatal(err)
		}
		moved := filepath.Join(sb.Dir, "moved-terma", "terma")
		recorded, _ := json.Marshal(abs(sb.Terma))
		gone, _ := json.Marshal(moved)
		if !strings.Contains(string(src), `"hookCommand":[`+string(recorded)) {
			t.Fatalf("the plugin does not run %s", sb.Terma)
		}
		sb.writeAbs(plugin, strings.Replace(string(src), `"hookCommand":[`+string(recorded), `"hookCommand":[`+string(gone), 1))

		sid := sb.OpenCodeRun(b, sb.Repo, "", openCodePrompt)
		time.Sleep(8 * time.Second)
		e := sb.Receiver.evidence()
		if n := openCodeAgentRecords(e, sid); n != 0 {
			t.Errorf("a session no hook could claim reached upstream: %d records", n)
		}
		for _, r := range e.logs {
			if fromTerma(r) && r.Attrs["session.id"] == sid {
				t.Errorf("a hook record of the session reached upstream: %s", r.EventName)
			}
		}

		if !openCode2(b) {
			var warnings, seen []string
			logs, _ := filepath.Glob(filepath.Join(sb.Home, ".local", "share", "opencode", "log", "*"))
			for _, path := range logs {
				data, _ := os.ReadFile(path)
				seen = append(seen, fmt.Sprintf("%s (%d bytes, %d lines naming terma)", filepath.Base(path), len(data), strings.Count(string(data), "terma")))
				for line := range strings.Lines(string(data)) {
					if strings.Contains(line, "terma: cannot run") {
						warnings = append(warnings, strings.TrimSpace(line))
					}
				}
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], moved) {
				t.Errorf("OpenCode's log holds %d warnings of terma's, want one naming %s: %q (log files: %q)", len(warnings), moved, warnings, seen)
			}
		}

		if out := sb.doctor(); !strings.Contains(out, moved) {
			t.Errorf("terma doctor does not name %s:\n%s", moved, out)
		}
		finishOpenCode(t, sb)
	})
}

func TestOpenCodeSetup(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		track(t)
		sb := New(t, Isolated)
		var calls atomic.Int32
		provider := httptest.NewServer(openAIChatProvider(&calls))
		t.Cleanup(provider.Close)
		sb.UseOpenCodeProvider(provider.URL)
		out := sb.UseOpenCode(b)
		if !strings.Contains(out, "Restart OpenCode to load terma's plugin") {
			t.Errorf("setup did not say to restart OpenCode:\n%s", out)
		}
		src, err := os.ReadFile(filepath.Join(sb.Home, ".config", "opencode", "plugins", "terma.js"))
		if err != nil {
			t.Fatalf("setup wrote no plugin: %v", err)
		}
		line, ok := "", false
		for l := range strings.Lines(string(src)) {
			if rest, found := strings.CutPrefix(l, "const CONFIG = "); found {
				line, ok = strings.TrimSpace(rest), true
			}
		}
		var cfg struct {
			Endpoint    string   `json:"endpoint"`
			HookCommand []string `json:"hookCommand"`
		}
		if !ok || json.Unmarshal([]byte(line), &cfg) != nil {
			t.Fatalf("the plugin's CONFIG is not setup's: %q", line)
		}
		shim := filepath.Join(sb.pathDir(), exeName("terma"))
		if len(cfg.HookCommand) != 2 || cfg.HookCommand[0] != shim || cfg.HookCommand[1] != "hook" {
			t.Errorf("the plugin runs %q, want %s hook", cfg.HookCommand, shim)
		}
		if !strings.Contains(cfg.Endpoint, sb.relayAddr) {
			t.Errorf("the plugin exports to %q, not the relay on %s", cfg.Endpoint, sb.relayAddr)
		}
		doctor := sb.doctor()
		exporting := false
		for l := range strings.Lines(doctor) {
			f := strings.Fields(l)
			if len(f) < 2 {
				continue
			}
			check := strings.Join(f[1:min(len(f), 5)], " ")
			exporting = exporting || f[0] == "✓" && strings.HasPrefix(check, "agent exporting to Terma")
			if (f[0] == "✗" || f[0] == "!") && !strings.HasPrefix(check, "terma on PATH") {
				t.Errorf("terma doctor reports a problem: %s", strings.TrimSpace(l))
			}
		}
		if !exporting || t.Failed() {
			t.Errorf("terma doctor:\n%s", doctor)
		}
	})
}

func TestOpenCodeBackgroundService(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		if !openCode2(b) {
			t.Skip("OpenCode 1 has no background service")
		}
		track(t)
		const file = "TERMA_SERVICE_WRITE.txt"
		sb := New(t, Isolated, WithRepositories("github.com/acme/repo", "github.com/acme/other"))
		other := sb.newRepo("other", "https://github.com/acme/other.git")
		stray := sb.newRepo("stray", "https://github.com/someone/stray.git")
		write := openCodeCallFor(b, "call_w", openCodeIntent{writePath: filepath.Join(other, file), content: "TERMA_SERVICE\n"})
		openCodeRelayIn(sb, b, true, func(*Sandbox) []openCodeStep {
			return []openCodeStep{{text: "TERMA_TELEMETRY_REPLY"}, {calls: []openCodeCall{write}}}
		})

		service := func(verb string) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, b.Path, "service", verb)
			cmd.Dir, cmd.Env, cmd.WaitDelay = sb.Repo, sb.termaEnv(), 5*time.Second
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("opencode service %s: %v\n%s", verb, err, out)
			}
		}
		t.Cleanup(func() {
			service("stop")
			if !waitUntil(15*time.Second, func() bool { return len(sb.openCodeProcesses(b)) == 0 }) {
				t.Errorf("OpenCode processes of the sandbox outlived `opencode service stop`: %v", sb.openCodeProcesses(b))
			}
			if !waitUntil(10*time.Second, func() bool { return len(sb.termaHookProcesses()) == 0 }) {
				t.Errorf("terma hook processes of the sandbox outlived `opencode service stop`: %v", sb.termaHookProcesses())
			}
		})
		sb.requireOpenCodeSandbox(b)
		service("start")

		first := sb.openCodeRun(b, sb.Repo, "", "First. TERMA_OPENCODE_PROMPT", nil, true, nil)
		second := sb.openCodeRun(b, other, "", "Write it. TERMA_OPENCODE_PROMPT", nil, true, nil)
		third := sb.openCodeRun(b, stray, "", "Stray. TERMA_STRAY_WORK", nil, true, nil)
		if first == second || second == third || first == third {
			t.Fatalf("the service ran sessions %s, %s, %s: want three", first, second, third)
		}

		var e telemetryEvidence
		if !waitUntil(45*time.Second, func() bool {
			e = sb.Receiver.evidence()
			return len(openCodeCalls(e, first)) > 0 && len(openCodeCalls(e, second)) >= 2 &&
				len(termaDelivered(e, "terma.files.touched", second)) > 0 &&
				len(termaDelivered(e, "terma.session.start", first)) > 0 && len(termaDelivered(e, "terma.session.start", second)) > 0
		}) {
			t.Fatalf("the service's sessions did not arrive whole: first %d calls, second %d calls, %d touches; relay %v",
				len(openCodeCalls(e, first)), len(openCodeCalls(e, second)), len(termaDelivered(e, "terma.files.touched", second)), sb.RelayStats())
		}
		time.Sleep(5 * time.Second)
		e = sb.Receiver.evidence()

		ids := map[string]int{}
		for _, s := range e.spans {
			if s.Scope == openCodeScope {
				ids[fmt.Sprintf("%x", s.Proto.GetSpanId())]++
			}
		}
		for id, n := range ids {
			if n > 1 {
				t.Errorf("span %s arrived %d times", id, n)
			}
		}
		for sid, repo := range map[string]string{first: "https://github.com/acme/repo", second: "https://github.com/acme/other"} {
			calls := map[string]int{}
			for _, s := range openCodeSpans(e, sid, "") {
				key := s.Attrs["opencode.call.id"] + s.Attrs["gen_ai.tool.call.id"]
				calls[key]++
				if got := s.Resource["vcs.repository.url.full"]; got != repo {
					t.Errorf("session %s's %s arrived under %q, want %s", sid, s.Name, got, repo)
				}
			}
			for key, n := range calls {
				if n > 1 {
					t.Errorf("session %s's call %s arrived %d times", sid, key, n)
				}
			}
			prompts := openCodeRecords(e, sid, "opencode.user_prompt")
			if len(prompts) != 1 {
				t.Errorf("session %s has %d prompt records, want one", sid, len(prompts))
			}
			for _, r := range prompts {
				if got := r.Resource["vcs.repository.url.full"]; got != repo {
					t.Errorf("session %s's prompt arrived under %q, want %s", sid, got, repo)
				}
			}
			starts := termaDelivered(e, "terma.session.start", sid)
			if len(starts) != 1 {
				t.Errorf("session %s has %d terma.session.start, want one", sid, len(starts))
			}
			for _, r := range starts {
				if got := recordRepository(r); got != repo {
					t.Errorf("session %s's terma.session.start names %q, want %s: %v %v", sid, got, repo, r.Resource, r.Attrs)
				}
			}
		}
		writes := openCodeSpans(e, second, "execute_tool "+write.name)
		touches := termaDelivered(e, "terma.files.touched", second)
		if len(writes) != 1 || len(touches) != 1 {
			t.Fatalf("%d write spans and %d touches of the second session, want one each", len(writes), len(touches))
		}
		if got, want := touches[0].Attrs["gen_ai.tool.call.id"], writes[0].Attrs["gen_ai.tool.call.id"]; got != want {
			t.Errorf("the touch names call %q, the write span %q", got, want)
		}
		if got := recordRepository(touches[0]); got != "https://github.com/acme/other" {
			t.Errorf("the touch names repository %q, want the second's: %v %v", got, touches[0].Resource, touches[0].Attrs)
		}
		if n := openCodeAgentRecords(e, third); n != 0 {
			t.Errorf("the session in a folder no project collects reached upstream: %d records", n)
		}
		for _, r := range e.logs {
			if fromTerma(r) && r.Attrs["session.id"] == third {
				t.Errorf("a hook record of the uncollected session reached upstream: %s", r.EventName)
			}
		}
		if leaked := leakedFieldsOf(e, "TERMA_STRAY_WORK"); len(leaked) > 0 {
			t.Errorf("the uncollected session's prompt reached upstream: %v", leaked)
		}
		finishOpenCode(t, sb)
	})
}

func recordRepository(r LogRecord) string {
	if v := r.Resource["vcs.repository.url.full"]; v != "" {
		return v
	}
	return r.Attrs["vcs.repository.url.full"]
}

func (sb *Sandbox) openCodeProcesses(b Binary) []string {
	exe, err := filepath.EvalSymlinks(b.Path)
	if err != nil {
		exe = b.Path
	}
	var out []string
	if runtime.GOOS == "linux" {
		procs, _ := filepath.Glob("/proc/[0-9]*")
		for _, p := range procs {
			if target, err := os.Readlink(filepath.Join(p, "exe")); err != nil || target != exe {
				continue
			}
			env, _ := os.ReadFile(filepath.Join(p, "environ"))
			if slices.Contains(strings.Split(string(env), "\x00"), "HOME="+sb.Home) {
				out = append(out, filepath.Base(p))
			}
		}
		return out
	}
	ps, _ := exec.Command("ps", "-axo", "pid=,comm=").Output()
	for l := range strings.Lines(string(ps)) {
		if pid, comm, ok := strings.Cut(strings.TrimSpace(l), " "); ok && strings.TrimSpace(comm) == exe {
			out = append(out, pid)
		}
	}
	return out
}

func (sb *Sandbox) termaHookProcesses() []string {
	var out []string
	if runtime.GOOS == "linux" {
		procs, _ := filepath.Glob("/proc/[0-9]*")
		for _, p := range procs {
			cmd, err := os.ReadFile(filepath.Join(p, "cmdline"))
			if err != nil {
				continue
			}
			args := strings.Split(strings.TrimRight(string(cmd), "\x00"), "\x00")
			if len(args) < 3 || args[1] != "hook" || !strings.HasPrefix(args[2], "opencode-") {
				continue
			}
			env, _ := os.ReadFile(filepath.Join(p, "environ"))
			if slices.Contains(strings.Split(string(env), "\x00"), "HOME="+sb.Home) {
				out = append(out, filepath.Base(p)+" "+args[2])
			}
		}
		return out
	}
	ps, _ := exec.Command("ps", "-axo", "pid=,command=").Output()
	for l := range strings.Lines(string(ps)) {
		if f := strings.Fields(l); len(f) >= 4 && f[2] == "hook" && strings.HasPrefix(f[3], "opencode-") {
			out = append(out, f[0]+" "+f[3])
		}
	}
	return out
}

func (sb *Sandbox) UseOpenCodeMCP(server string) {
	t := sb.T
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	editJSON(t, filepath.Join(sb.Home, ".config", "opencode", "opencode.json"), func(doc map[string]any) {
		doc["mcp"] = map[string]any{server: map[string]any{"type": "local", "command": []string{exe, echoMCPArg}, "enabled": true}}
	})
}
