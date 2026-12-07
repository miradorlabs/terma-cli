package relay

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

var (
	pinnedPromptFields     = []string{"prompt", "prompt_text", "response", "user_prompt"}
	pinnedPromptDropFields = []string{"gen_ai.prompt", "gen_ai.completion", "gen_ai.input.messages", "gen_ai.output.messages", "gen_ai.system_instructions",
		"gen_ai.tool.definitions",
		"omp.gen_ai.request.messages", "omp.gen_ai.response.text",
		"request_text", "response_text", "opencode.error.message",
		"pi.error.message", "pi.compaction.summary",
		"error", "reason", "reasoning", "routing.reasoning", "metadata", "value", "key", "from", "db", "query_script", "scope",
		"gen_ai.tool.description", "gen_ai.agent.description", "gen_ai.request.stop_sequences",
		"exception.message", "github.copilot.shutdown_type"}
	pinnedResourcePromptFields = []string{"process.command_args", "process.command_line"}
	pinnedPromptBodyEvents     = []string{"opencode.user_prompt", "opencode.session.title", "opencode.session.created", "pi.user_prompt", "pi.session.title", "omp.user_prompt", "hermes.user_prompt", "hermes.assistant_response", "dsh.user_prompt", "dsh.assistant_response"}
	pinnedToolContentFields    = []string{"tool_parameters", "tool_input", "full_command", "bash_command", "arguments", "output",
		"gen_ai.tool.call.arguments", "gen_ai.tool.call.result", "opencode.tool.file_path", "opencode.session.directory",
		"opencode.error.message", "opencode.tool.files", "opencode.tool.title",
		"pi.error.message", "pi.compaction.summary", "pi.tool.files",
		"function_args", "hook_input", "hook_output", "stdout", "stderr",
		"github.copilot.tool.parameters.command", "github.copilot.tool.parameters.file_path",
		"github.copilot.git.repository", "github.copilot.github.org", "github.copilot.git.branch", "github.copilot.git.commit_sha",
		"github.copilot.context.skills", "github.copilot.context.custom_agent_names",
		"exception.message", "github.copilot.shutdown_type",
		"omp.gen_ai.request.messages", "omp.gen_ai.response.tool_calls",
		"tool_output", "error_message",
		"terma.skill.name", "file_path", "result", "cwd"}
	pinnedMessageFields     = []string{"gen_ai.input.messages", "gen_ai.output.messages"}
	pinnedToolContentEvents = []string{"tool.output", "tool.input"}
	pinnedSessionKeys       = []string{"session.id@terma-pi", "session.id@terma-opencode", "session.id@ai.xai.grok_code", "session.id", "conversation.id", "gen_ai.conversation.id@@oh-my-pi/pi-agent-core", "gen_ai.conversation.id", "thread.id", "thread_id"}
)

func TestComposedRulesArePinned(t *testing.T) {
	t.Parallel()
	for _, s := range []struct {
		name      string
		got, want []string
	}{
		{"prompt fields", testRules.promptFields, pinnedPromptFields},
		{"prompt drop fields", testRules.promptDropFields, pinnedPromptDropFields},
		{"prompt body events", testRules.promptBodyEvents, pinnedPromptBodyEvents},
		{"resource prompt fields", testRules.resourcePromptFields, pinnedResourcePromptFields},
		{"message fields", testRules.messageFields, pinnedMessageFields},
		{"tool content fields", testRules.toolContentFields, pinnedToolContentFields},
		{"tool content events", testRules.toolContentEvents, pinnedToolContentEvents},
		{"start events", testRules.startEvents, []string{"codex.conversation_starts"}},
	} {
		if got, want := slices.Sorted(slices.Values(s.got)), slices.Sorted(slices.Values(s.want)); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", s.name, got, want)
		}
	}
	var keys, numericRejected []string
	for _, k := range testRules.sessionKeys {
		name := k.Attr
		if k.Scope != "" {
			name += "@" + k.Scope
		}
		keys = append(keys, name)
		if k.RejectNumeric {
			numericRejected = append(numericRejected, k.Attr)
		}
	}
	if !slices.Equal(keys, pinnedSessionKeys) {
		t.Errorf("session key precedence = %q, want %q", keys, pinnedSessionKeys)
	}
	if !slices.Equal(numericRejected, []string{"thread.id", "thread_id"}) {
		t.Errorf("numeric ids rejected for %q", numericRejected)
	}
}

func TestNoDeclaredContentKeyIsSafe(t *testing.T) {
	t.Parallel()
	for _, c := range testCapturers {
		r := c.CaptureRules()
		for _, key := range slices.Concat(r.PromptFields, r.PromptDropFields, r.MessageFields, r.ResourcePromptFields, r.ToolContentFields) {
			if testRules.safeKey(key) {
				t.Errorf("%T declares %q as content, and allow.go lists it safe", c, key)
			}
		}
	}
}

func TestEveryExportingAgentDeclaresItsShape(t *testing.T) {
	t.Parallel()
	reg := builtin.Agents("")
	for _, a := range reg.All() {
		_, correlates := a.(shape.Correlator)
		_, captures := a.(shape.Capturer)
		if correlates != captures {
			t.Errorf("%s declares one half of its telemetry shape", a.Name())
		}
	}
	if n, m := len(testCorrelators), len(reg.With[shape.Capturer]()); n == 0 || n != m {
		t.Fatalf("%d correlators, %d capturers", n, m)
	}
}

func TestPolicyMatrixPerAgent(t *testing.T) {
	t.Parallel()
	for _, c := range testCapturers {
		agent := strings.TrimPrefix(fmt.Sprintf("%T", c), "*")
		session := shape.SessionID
		if cor, ok := c.(shape.Correlator); ok && len(cor.Correlation().SessionKeys) > 0 {
			session = cor.Correlation().SessionKeys[0]
		}
		rules := c.CaptureRules()
		for _, global := range []bool{false, true} {
			for _, prompts := range []bool{false, true} {
				for _, toolContent := range []bool{false, true} {
					name := fmt.Sprintf("%s/global=%v/prompts=%v/tools=%v", agent, global, prompts, toolContent)
					t.Run(name, func(t *testing.T) {
						got := deliverThroughRelay(t, global, Policy{IncludePrompts: prompts, IncludeToolContent: toolContent}, session, rules)
						mixed := func(key string) bool {
							return slices.Contains(rules.ToolContentFields, key) &&
								(slices.Contains(rules.PromptFields, key) || slices.Contains(rules.PromptDropFields, key))
						}
						check := func(kind string, keys []string, allowed bool) {
							for _, key := range keys {
								allowed := allowed
								if mixed(key) {
									allowed = prompts && toolContent
								}
								leaked := strings.Contains(got, sentinel(key))
								if kind == "tool content event" {
									leaked = strings.Contains(got, key)
								}
								if leaked != allowed {
									t.Errorf("%s %q: in the export %v, policy allows %v", kind, key, leaked, allowed)
								}
							}
						}
						check("prompt field", rules.PromptFields, prompts)
						check("prompt drop field", rules.PromptDropFields, prompts)
						check("prompt body event", rules.PromptBodyEvents, prompts)
						check("resource prompt field", rules.ResourcePromptFields, prompts)
						check("tool content field", rules.ToolContentFields, toolContent)
						check("tool content event", rules.ToolContentEvents, toolContent)
					})
				}
			}
		}
	}
}

func sentinel(key string) string { return "SENTINEL<" + key + ">" }

func deliverThroughRelay(t *testing.T, global bool, pol Policy, key shape.SessionKey, rules shape.CaptureRules) string {
	t.Helper()
	u := newUpstream(t)
	f := newFixture()
	pol.Endpoint, pol.Key = u.srv.URL, "key"
	opts := Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, Lookup: f.lookup, Now: f.clock,
		Resolve: func(claim.Claim) (Policy, error) { return pol, nil }}
	sid, sessionKey := "S", key.Attr
	if global {
		opts.CatchAll = func() (claim.Claim, bool) { return claim.Claim{ProjectID: "project"}, true }
		if key.Claimed {
			f.claims[sid] = claim.Claim{ProjectID: "project"}
		}
	} else {
		f.claims[sid] = claim.Claim{ProjectID: "p1"}
		pol.RequireClaim = true
	}
	r := newRelay(opts)
	runRelay(t, r)
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)

	var attrs []*commonpb.KeyValue
	for _, key := range slices.Concat(rules.PromptFields, rules.PromptDropFields, rules.ToolContentFields) {
		attrs = append(attrs, kv(key, sentinel(key)))
	}
	var resAttrs []*commonpb.KeyValue
	for _, key := range rules.ResourcePromptFields {
		resAttrs = append(resAttrs, kv(key, sentinel(key)))
	}
	recs := []*logspb.LogRecord{{Attributes: append([]*commonpb.KeyValue{kv(sessionKey, sid)}, attrs...)}}
	for _, event := range rules.PromptBodyEvents {
		recs = append(recs, &logspb.LogRecord{Attributes: []*commonpb.KeyValue{kv(sessionKey, sid), kv("event.name", event)},
			Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: sentinel(event)}}})
	}
	logs := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: &resourcepb.Resource{Attributes: resAttrs},
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: key.Scope}, LogRecords: recs}}}}}
	sp := &tracepb.Span{TraceId: make([]byte, 16), SpanId: []byte{1, 2, 3, 4, 5, 6, 7, 8}, Name: "turn",
		Attributes: append([]*commonpb.KeyValue{kv(sessionKey, sid)}, attrs...)}
	sp.TraceId[0] = 1
	for _, event := range rules.ToolContentEvents {
		sp.Events = append(sp.Events, &tracepb.Span_Event{Name: event})
	}
	traces := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: &resourcepb.Resource{Attributes: resAttrs},
		ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: key.Scope}, Spans: []*tracepb.Span{sp}}}}}}

	for path, msg := range map[string]proto.Message{"/v1/logs": logs, "/v1/traces": traces} {
		body, err := proto.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if code := post(t, srv, path, body, "application/x-protobuf", token, false); code != http.StatusOK {
			t.Fatalf("%s = %d", path, code)
		}
	}
	want := len(recs)
	waitForCounters(t, r, func(c map[string]int) bool {
		return c["forwarded.logs"] == want && c["forwarded.traces"] == 1
	})
	u.mu.Lock()
	defer u.mu.Unlock()
	var all strings.Builder
	for _, req := range u.requests {
		all.Write(req.body)
	}
	return all.String()
}

func TestWithheldBodyOnlyNamesItsEvent(t *testing.T) {
	t.Parallel()
	for body, kept := range map[string]bool{
		"api_request":             true,
		"claude_code.api_request": true,
		"PRIVATE.api_request":     false,
		"api_request PRIVATE":     false,
	} {
		lr := &logspb.LogRecord{Attributes: []*commonpb.KeyValue{kv("event.name", "api_request")},
			Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}}}
		testRules.withhold(&part{msg: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{lr}}}}}}}, false, false, map[string]int{})
		if got := lr.Body.GetStringValue() == body; got != kept {
			t.Errorf("body %q kept %v, want %v", body, got, kept)
		}
	}
}

func TestSessionKeyPrecedence(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		scope   string
		attrs   []*commonpb.KeyValue
		want    string
		claimed bool
	}{
		{"", []*commonpb.KeyValue{kv("thread.id", "T"), kv("conversation.id", "C"), kv("session.id", "S")}, "S", false},
		{"", []*commonpb.KeyValue{kv("thread.id", "T"), kv("gen_ai.conversation.id", "G"), kv("conversation.id", "C")}, "C", true},
		{"", []*commonpb.KeyValue{kv("thread_id", "U"), kv("thread.id", "T")}, "T", true},
		{"", []*commonpb.KeyValue{kv("thread.id", "4242"), kv("thread_id", "U")}, "U", true},
		{"", []*commonpb.KeyValue{kv("thread.id", "4242")}, "", false},
		{"@oh-my-pi/pi-agent-core", []*commonpb.KeyValue{kv("gen_ai.conversation.id", "G")}, "G", true},
		{"github.copilot", []*commonpb.KeyValue{kv("gen_ai.conversation.id", "G")}, "G", false},
		{"", []*commonpb.KeyValue{kv("gen_ai.conversation.id", "G")}, "G", false},
	} {
		if got, claimed := testRules.sessionOf(c.scope, c.attrs, nil); got != c.want || claimed != c.claimed {
			t.Errorf("%q %v: session %q claimed %v, want %q %v", c.scope, c.attrs, got, claimed, c.want, c.claimed)
		}
	}
	if got, _ := testRules.sessionOf("", nil, []*commonpb.KeyValue{kv("session.id", "R")}); got != "R" {
		t.Errorf("resource session %q, want R", got)
	}
}

func TestCompactionAndSkillEventsUnderAllContentPolicies(t *testing.T) {
	t.Parallel()
	policies := []struct {
		name                 string
		prompts, toolContent bool
	}{
		{"metadata_only", false, false},
		{"prompts_only", true, false},
		{"tools_only", false, true},
		{"full", true, true},
	}
	for _, pol := range policies {
		t.Run(pol.name, func(t *testing.T) {
			comp := &logspb.LogRecord{
				EventName: semconv.TermaCompactionEvent,
				Attributes: []*commonpb.KeyValue{
					kv("event.name", semconv.TermaCompactionEvent),
					kv(semconv.SessionIDKey, "s1"),
					kv(semconv.GenAIMainAgentNameKey, "opencode"),
					kv(semconv.TermaEvidenceSourceKey, "opencode_plugin"),
					kv(semconv.TermaTurnIDKey, "turn-1"),
					kv(semconv.TermaCompactionItemIDKey, "cmp-1"),
					kv(semconv.TermaCompactionTriggerKey, semconv.TermaCompactionTriggerAuto),
					kv(semconv.GenAIConversationCompactedKey, "true"),
				},
			}
			promptSkill := &logspb.LogRecord{
				EventName: semconv.TermaSkillLoadedEvent,
				Attributes: []*commonpb.KeyValue{
					kv("event.name", semconv.TermaSkillLoadedEvent),
					kv(semconv.SessionIDKey, "s1"),
					kv(semconv.GenAIMainAgentNameKey, "pi"),
					kv(semconv.TermaEvidenceSourceKey, "pi_extension"),
					kv(semconv.TermaTurnIDKey, "turn-1"),
					kv(semconv.TermaSkillNameKey, "secret-prompt-skill"),
					kv(semconv.TermaSkillSourceKey, semconv.TermaSkillSourcePrompt),
					kv(semconv.TermaSkillTriggerKey, semconv.TermaSkillTriggerUser),
				},
			}
			toolSkill := &logspb.LogRecord{
				EventName: semconv.TermaSkillLoadedEvent,
				Attributes: []*commonpb.KeyValue{
					kv("event.name", semconv.TermaSkillLoadedEvent),
					kv(semconv.SessionIDKey, "s1"),
					kv(semconv.GenAIMainAgentNameKey, "opencode"),
					kv(semconv.TermaEvidenceSourceKey, "opencode_plugin"),
					kv(semconv.TermaTurnIDKey, "turn-1"),
					kv(semconv.TermaSkillNameKey, "secret-tool-skill"),
					kv(semconv.TermaSkillSourceKey, semconv.TermaSkillSourceTool),
					kv(semconv.TermaSkillTriggerKey, semconv.TermaSkillTriggerModel),
				},
			}
			unclassified := map[string]int{}
			msg := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{comp, promptSkill, toolSkill}}}}}}
			testRules.withhold(&part{msg: msg}, pol.prompts, pol.toolContent, unclassified)
			if len(unclassified) != 0 {
				t.Fatalf("unexpected unclassified keys under %s: %v", pol.name, unclassified)
			}
			for _, req := range []string{semconv.GenAIMainAgentNameKey, semconv.TermaEvidenceSourceKey, semconv.TermaTurnIDKey, semconv.TermaCompactionItemIDKey} {
				if attrString(comp.Attributes, req) == "" {
					t.Errorf("compaction lost required attr %s under %s", req, pol.name)
				}
			}
			if got := attrString(promptSkill.Attributes, semconv.TermaSkillNameKey) != ""; got != pol.prompts {
				t.Errorf("prompt skill name kept=%v under %s, want %v", got, pol.name, pol.prompts)
			}
			if got := attrString(toolSkill.Attributes, semconv.TermaSkillNameKey) != ""; got != pol.toolContent {
				t.Errorf("tool skill name kept=%v under %s, want %v", got, pol.name, pol.toolContent)
			}
			for _, lr := range []*logspb.LogRecord{promptSkill, toolSkill} {
				if attrString(lr.Attributes, semconv.GenAIMainAgentNameKey) == "" || attrString(lr.Attributes, semconv.TermaEvidenceSourceKey) == "" {
					t.Errorf("skill event lost required identity attrs under %s: %v", pol.name, lr.Attributes)
				}
			}
			span := &tracepb.Span{
				TraceId: make([]byte, 16),
				SpanId:  []byte{1, 2, 3, 4, 5, 6, 7, 8},
				Name:    "execute_tool read",
				Attributes: []*commonpb.KeyValue{
					kv(semconv.SessionIDKey, "s1"),
					kv(semconv.TermaSkillNameKey, "secret-span-skill"),
					kv(semconv.TermaSkillSourceKey, semconv.TermaSkillSourceTool),
				},
			}
			span.TraceId[0] = 1
			traceMsg := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span}}}}}}
			testRules.withhold(&part{msg: traceMsg}, pol.prompts, pol.toolContent, unclassified)
			if len(unclassified) != 0 {
				t.Fatalf("unexpected unclassified span keys under %s: %v", pol.name, unclassified)
			}
			if got := attrString(span.Attributes, semconv.TermaSkillNameKey) != ""; got != pol.toolContent {
				t.Errorf("span skill name kept=%v under %s, want %v", got, pol.name, pol.toolContent)
			}
			if attrString(span.Attributes, semconv.TermaSkillSourceKey) != semconv.TermaSkillSourceTool {
				t.Errorf("span skill source lost under %s: %v", pol.name, span.Attributes)
			}
		})
	}
}
