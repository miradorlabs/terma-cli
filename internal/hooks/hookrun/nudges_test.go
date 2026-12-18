package hookrun_test

import (
	"slices"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func testConsent(tool string, c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, tool)
}

func TestNudgeCaptureContent(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	for _, tc := range []struct {
		name                                   string
		prompts, tools, selected, global, want bool
	}{
		{"selected", true, true, true, false, true},
		{"global", true, true, false, true, true},
		{"unselected", true, true, false, false, false},
		{"no prompts", false, true, true, false, false},
		{"no tools", true, false, true, false, false},
		{"global without tools", true, false, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := hookrun.Env{Cwd: root, StateDir: dir, Spool: sp, Policy: hookruntest.Admitting(root), ConsentForTool: testConsent}
			env.Policy.IncludePrompts, env.Policy.IncludeToolContent = tc.prompts, tc.tools
			if tc.global {
				env.Policy.Mode = config.ModeGlobal
			}
			if tc.selected {
				env.Agents = []string{"testharness"}
			}
			n := coach.Nudge{Kind: semconv.TermaNudgeKindFail, Tool: "mcp/server:read-v1.0", Text: "Try another tool after mcp/server:read-v1.0"}
			env.EmitNudges(t.Context(), "testharness", "s1", "PostToolUse", "turn", []coach.Nudge{n})
			events := hookruntest.Spooled(t, sp)
			if len(events) != 1 || events[0].Attrs[semconv.TermaNudgeToolKey] != "mcp_server:read-v1.0" {
				t.Fatalf("nudge metadata = %+v", events)
			}
			text, ok := events[0].Attrs[semconv.TermaNudgeTextKey]
			if ok != tc.want || ok && text != n.Text {
				t.Fatalf("text present = %v, want %v, text = %v", ok, tc.want, text)
			}
		})
	}
}

func TestEmitNudgesThroughSpoolAndOTLP(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	env := hookrun.Env{Cwd: root, StateDir: dir, Spool: sp, Policy: hookruntest.Admitting(root), Project: hookruntest.ProjectID, Agents: []string{"testharness"}, ConsentForTool: testConsent}
	n := coach.Nudge{Kind: semconv.TermaNudgeKindFail, Tool: "run", Count: 3, Text: "Try another approach.\n" + coach.MuteHint, GuideID: "rules", GuideVersion: 17, GuideSource: coach.SourceServer}
	env.EmitNudges(t.Context(), "testharness", "s1", "PostToolUse", "turn", []coach.Nudge{n, n})
	core := coach.Nudge{Kind: semconv.TermaNudgeKindCore, Text: "Core", GuideID: "default", GuideVersion: 4, GuideSource: coach.SourceEmbedded}
	env.EmitNudges(t.Context(), "testharness", "s1", "SessionStart", "", []coach.Nudge{core, {Kind: "self"}, {Kind: semconv.TermaNudgeKindBackstop}})
	events := hookruntest.Spooled(t, sp)
	if len(events) != 3 {
		t.Fatalf("spooled %s", hookruntest.Names(events))
	}
	logs, err := delivery.HookLogs(hookruntest.ProjectID, events...)
	if err != nil {
		t.Fatal(err)
	}
	scope := logs.GetResourceLogs()[0].GetScopeLogs()[0]
	if scope.GetScope().GetName() != "terma-cli" || len(scope.GetLogRecords()) != 3 {
		t.Fatalf("scope = %v", scope)
	}
	seen := map[string]bool{}
	for i, lr := range scope.GetLogRecords() {
		if lr.GetEventName() != semconv.TermaNudgeEvent || events[i].Account != hookruntest.Account {
			t.Fatalf("wrong name or lane: %+v", events[i])
		}
		attrs := map[string]*commonpb.AnyValue{}
		for _, kv := range lr.GetAttributes() {
			attrs[kv.GetKey()] = kv.GetValue()
		}
		id := attrs[semconv.TermaObservationIDKey].GetStringValue()
		if id == "" || seen[id] {
			t.Fatalf("missing or repeated id %q", id)
		}
		seen[id] = true
		wantNudge, hook, turn := n, "PostToolUse", "turn"
		if i == 2 {
			wantNudge, hook, turn = core, "SessionStart", ""
			if _, ok := attrs[semconv.TermaTurnIDKey]; ok {
				t.Error("unexpected turn")
			}
		}
		for k, want := range map[string]string{
			semconv.GenAIMainAgentNameKey: "testharness",
			semconv.SessionIDKey:          "s1",
			semconv.TermaHookEventKey:     hook,
			semconv.TermaTurnIDKey:        turn,
			semconv.TermaNudgeKindKey:     wantNudge.Kind,
			semconv.TermaNudgeToolKey:     wantNudge.Tool,
			semconv.TermaNudgeTextKey:     wantNudge.Text,
			semconv.TermaGuideIDKey:       wantNudge.GuideID,
			semconv.TermaGuideSourceKey:   wantNudge.GuideSource,
		} {
			if got := attrs[k].GetStringValue(); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		for k, want := range map[string]int{
			semconv.TermaNudgeCountKey:   wantNudge.Count,
			semconv.TermaGuideVersionKey: wantNudge.GuideVersion,
		} {
			v, ok := attrs[k].GetValue().(*commonpb.AnyValue_IntValue)
			if !ok || v.IntValue != int64(want) {
				t.Errorf("%s = %v, want IntValue(%d)", k, attrs[k], want)
			}
		}
	}
}
