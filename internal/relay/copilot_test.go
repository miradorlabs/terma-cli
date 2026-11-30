package relay

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

const copilotConversation = "00000001-0000-4000-8000-000000000001"

const copilotDeniedConversation = "00000001-0000-4000-8000-000000000002"

func copilotRelay(t *testing.T, pol Policy, claimed bool) (*Relay, *upstream, *fixture) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "copilot_cli_traces.json"))
	if err != nil {
		t.Fatal(err)
	}
	return copilotRelayOf(t, pol, claimed, copilotConversation, body)
}

func copilotRelayOf(t *testing.T, pol Policy, claimed bool, conversation string, body []byte) (*Relay, *upstream, *fixture) {
	t.Helper()
	u := newUpstream(t)
	f := newFixture()
	if claimed {
		f.claims[conversation] = claim.Claim{ProjectID: "p1", Tool: "copilot"}
	}
	pol.Endpoint, pol.Key = u.srv.URL, "key-p1"
	r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, Lookup: f.lookup, Now: f.clock,
		Resolve: func(claim.Claim) (Policy, error) { return pol, nil }})
	runRelay(t, r)
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	if code := post(t, srv, "/"+token+"/v1/traces", body, "application/json", "", false); code != http.StatusOK {
		t.Fatalf("the relay answered %d to an export by its path token", code)
	}
	return r, u, f
}

func (u *upstream) sent() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var b strings.Builder
	for _, req := range u.requests {
		b.Write(req.body)
	}
	return b.String()
}

func TestRelayForwardsAClaimedCopilotSession(t *testing.T) {
	t.Parallel()
	r, u, _ := copilotRelay(t, Policy{IncludePrompts: true, IncludeToolContent: true}, true)
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.traces"] == 8 })
	sent := u.sent()
	for _, want := range []string{copilotConversation, "PROMPT-TEXT", "REPLY-TEXT", "*** Begin Patch", "env | grep -c OTEL_EXPORTER", "gpt-6-luna"} {
		if !strings.Contains(sent, want) {
			t.Errorf("the forwarded session lacks %q", want)
		}
	}
}

func TestRelayWithholdsCopilotContent(t *testing.T) {
	t.Parallel()
	r, u, _ := copilotRelay(t, Policy{}, true)
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.traces"] == 8 })
	sent := u.sent()
	for _, content := range []string{"PROMPT-TEXT", "REPLY-TEXT", "SYSTEM-INSTRUCTIONS", "TOOL-DEFINITION", "TOOL-DESCRIPTION",
		"Begin Patch", "a.txt", "grep -c", "completed with exit code"} {
		if strings.Contains(sent, content) {
			t.Errorf("content left the machine: %q", content)
		}
	}
	for name := range r.Stats().Snapshot().Counters {
		if strings.HasPrefix(name, "unclassified.") {
			t.Errorf("the relay withheld a key no rule names: %s", name)
		}
	}
	for _, kept := range []string{copilotConversation, "gen_ai.usage.input_tokens", "gen_ai.usage.cache_read.input_tokens", "gpt-6-luna",
		"apply_patch", "gen_ai.tool.call.id", "github.copilot.interaction_id", "github.copilot.nano_aiu", "process.exit.code", "invoke_agent"} {
		if !strings.Contains(sent, kept) {
			t.Errorf("the forwarded session lacks %q", kept)
		}
	}
}

func TestRelayDropsAnUnclaimedCopilotSession(t *testing.T) {
	t.Parallel()
	r, u, f := copilotRelay(t, Policy{IncludePrompts: true, IncludeToolContent: true}, false)
	f.mu.Lock()
	f.now = f.now.Add(DefaultTraceHold + time.Minute)
	f.mu.Unlock()
	waitForCounters(t, r, func(c map[string]int) bool { return c["dropped.unclaimed_expired.traces"] == 8 })
	if sent := u.sent(); sent != "" {
		t.Fatalf("an unclaimed session left the machine: %d bytes", len(sent))
	}
}

func (u *upstream) spans(t *testing.T) (spans map[string]*tracepb.Span, resources []*tracepb.ResourceSpans) {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	spans = map[string]*tracepb.Span{}
	for _, req := range u.requests {
		if req.path != "/v1/traces" {
			continue
		}
		var m tracepb.TracesData
		if err := proto.Unmarshal(req.body, &m); err != nil {
			t.Fatal(err)
		}
		for _, rs := range m.ResourceSpans {
			resources = append(resources, rs)
			for _, ss := range rs.ScopeSpans {
				for _, sp := range ss.Spans {
					spans[sp.Name] = sp
				}
			}
		}
	}
	return spans, resources
}

func unclassified(r *Relay) []string {
	var keys []string
	for name := range maps.Keys(r.Stats().Snapshot().Counters) {
		if key, ok := strings.CutPrefix(name, "unclassified."); ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func TestCopilotsEndKeysLeaveOnlyWithBothKindsOfContent(t *testing.T) {
	t.Parallel()
	text := &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "EXCEPTION-MESSAGE"}}
	for _, key := range []string{"exception.message", "github.copilot.shutdown_type"} {
		for _, site := range []FieldSite{SiteRecord, SiteResource} {
			for _, policy := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
				kv, _ := testRules.apply(FieldQuery{Key: key, Site: site}, text, policy[0], policy[1])
				if left, want := kv != nil, policy[0] && policy[1]; left != want {
					t.Errorf("%s on a %s with prompts %v and tool content %v: left %v, want %v", key, site, policy[0], policy[1], left, want)
				}
			}
		}
	}
}

func TestRelayKeepsHowACopilotCallFailed(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(filepath.Join("testdata", "copilot_cli_denied_tool_traces.json"))
	if err != nil {
		t.Fatal(err)
	}
	r, u, _ := copilotRelayOf(t, Policy{}, true, copilotDeniedConversation, body)
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.traces"] == 5 })
	sent := u.sent()
	for _, content := range []string{"PROMPT-TEXT", "REPLY-TEXT", "SYSTEM-INSTRUCTIONS", "TOOL-DEFINITION", "TOOL-DESCRIPTION",
		"TOOL-RESPONSE", "missing.txt", "STATUS-MESSAGE", "EXCEPTION-MESSAGE"} {
		if strings.Contains(sent, content) {
			t.Errorf("content left the machine: %q", content)
		}
	}
	spans, _ := u.spans(t)
	tool, permission := spans["execute_tool view"], spans["permission"]
	if tool == nil || permission == nil || len(tool.GetEvents()) != 1 {
		t.Fatalf("forwarded spans %q, want the denied tool's with its exception event and the permission's", slices.Sorted(maps.Keys(spans)))
	}
	if tool.GetStatus().GetCode() != tracepb.Status_STATUS_CODE_ERROR || tool.GetStatus().GetMessage() != "" {
		t.Errorf("the tool span's status is %v, want an error with no message", tool.GetStatus())
	}
	exception := tool.GetEvents()[0].GetAttributes()
	for _, kept := range []struct{ where, got, want string }{
		{"the tool span's error.type", attr(tool.GetAttributes(), "error.type"), "denied"},
		{"the tool span's session", attr(tool.GetAttributes(), "gen_ai.conversation.id"), copilotDeniedConversation},
		{"the exception's class", attr(exception, "exception.type"), "ToolError"},
		{"the exception's code", attr(exception, "github.copilot.error_code"), "denied"},
		{"the permission's kind", attr(permission.GetAttributes(), "github.copilot.permission.kind"), "read"},
		{"the permission's result", attr(permission.GetAttributes(), "github.copilot.permission.result"), "denied-no-approval-rule-and-could-not-request-from-user"},
	} {
		if kept.got != kept.want {
			t.Errorf("%s left as %q, want %q", kept.where, kept.got, kept.want)
		}
	}
	if got := unclassified(r); len(got) != 0 {
		t.Errorf("the relay withheld %q as no rule's, want none: the exception's message is content", got)
	}
}

func TestRelayKeepsWhatNamesCopilotsAgentHost(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "copilot_cli_denied_tool_traces.json"))
	if err != nil {
		t.Fatal(err)
	}
	text := func(key, value string) map[string]any {
		return map[string]any{"key": key, "value": map[string]any{"stringValue": value}}
	}
	var export map[string]any
	if err := json.Unmarshal(raw, &export); err != nil {
		t.Fatal(err)
	}
	rs := export["resourceSpans"].([]any)[0].(map[string]any)
	resource := rs["resource"].(map[string]any)
	resource["attributes"] = append(resource["attributes"].([]any), text("service.namespace", "vscode.agent-host"))
	for _, span := range rs["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any) {
		if sp := span.(map[string]any); strings.HasPrefix(sp["name"].(string), "execute_tool") {
			sp["attributes"] = append(sp["attributes"].([]any),
				text("github.copilot.tool.parameters.mcp_server_name", "MCP-SERVER"), text("github.copilot.tool.parameters.mcp_tool_name", "MCP-TOOL"))
		}
	}
	body, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	r, u, _ := copilotRelayOf(t, Policy{}, true, copilotDeniedConversation, body)
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.traces"] == 5 })
	spans, resources := u.spans(t)
	tool := spans["execute_tool view"]
	if tool == nil || len(resources) == 0 {
		t.Fatalf("forwarded spans %q under %d resources", slices.Sorted(maps.Keys(spans)), len(resources))
	}
	for _, rs := range resources {
		if got := attr(rs.GetResource().GetAttributes(), "service.namespace"); got != "vscode.agent-host" {
			t.Errorf("a resource left with service.namespace %q", got)
		}
	}
	if server, name := attr(tool.GetAttributes(), "github.copilot.tool.parameters.mcp_server_name"), attr(tool.GetAttributes(), "github.copilot.tool.parameters.mcp_tool_name"); server != "MCP-SERVER" || name != "MCP-TOOL" {
		t.Errorf("the tool span left naming MCP server %q and tool %q", server, name)
	}
}
