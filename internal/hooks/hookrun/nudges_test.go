package hookrun_test

import (
	"maps"
	"slices"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestNudgeEventExactAttributes(t *testing.T) {
	baseKeys := []string{
		hookrun.AttrProjectID,
		semconv.GenAIMainAgentNameKey,
		semconv.TermaGuideIDKey,
		semconv.TermaGuideSourceKey,
		semconv.TermaGuideVersionKey,
		semconv.TermaHookEventKey,
		semconv.TermaNudgeCountKey,
		semconv.TermaNudgeKindKey,
		semconv.TermaNudgeToolKey,
		semconv.TermaObservationIDKey,
		semconv.TermaTurnIDKey,
	}
	for _, tc := range []struct {
		name    string
		habitID string
	}{
		{"with habit", "theo/narrow-test"},
		{"without habit", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir, sp := hookruntest.Project(t)
			d := hookruntest.CoachGuide(t, dir)
			env := hookrun.Env{
				Cwd:      root,
				StateDir: dir,
				Spool:    sp,
				Policy:   hookruntest.Admitting(root),
				Project:  hookruntest.ProjectID,
				Agents:   []string{"testharness"},
				ConsentForTool: func(tool string, c hookrun.Consent) bool {
					return c.Global || slices.Contains(c.Agents, tool)
				},
			}
			env.Policy.IncludePrompts, env.Policy.IncludeToolContent = true, true
			n := coach.Nudge{
				Kind:         semconv.TermaNudgeKindFail,
				Tool:         "mcp/server:read-v1.0",
				Count:        3,
				Text:         "Try another tool after mcp/server:read-v1.0",
				HabitID:      tc.habitID,
				GuideID:      d.ID,
				GuideVersion: d.Version,
				GuideSource:  d.Source,
			}
			env.EmitNudges(t.Context(), "testharness", "s1", "PostToolUse", "turn", []coach.Nudge{n})
			events := hookruntest.Spooled(t, sp)
			if len(events) != 1 {
				t.Fatalf("spooled %d events, want 1", len(events))
			}
			attrs := events[0].Attrs
			wantKeys := slices.Clone(baseKeys)
			if tc.habitID != "" {
				wantKeys = append(wantKeys, semconv.TermaNudgeHabitIDKey)
			}
			slices.Sort(wantKeys)
			gotKeys := slices.Sorted(maps.Keys(attrs))
			if !slices.Equal(gotKeys, wantKeys) {
				t.Fatalf("attr keys = %v, want %v", gotKeys, wantKeys)
			}
			if attrs[semconv.TermaNudgeToolKey] != "mcp_server:read-v1.0" {
				t.Fatalf("tool = %v, want mcp_server:read-v1.0", attrs[semconv.TermaNudgeToolKey])
			}
			if tc.habitID != "" && attrs[semconv.TermaNudgeHabitIDKey] != tc.habitID {
				t.Fatalf("habit_id = %v, want %q", attrs[semconv.TermaNudgeHabitIDKey], tc.habitID)
			}
		})
	}
}

func TestEmitNudgesThroughSpoolAndOTLP(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	env := hookrun.Env{Cwd: root, StateDir: dir, Spool: sp, Policy: hookruntest.Admitting(root), Project: hookruntest.ProjectID}
	n := coach.Nudge{Kind: semconv.TermaNudgeKindFail, Tool: "run", Count: 3, Text: "Try another approach.\n" + coach.MuteHint, HabitID: "theo/narrow-test", GuideID: "rules", GuideVersion: 17, GuideSource: coach.SourceServer}
	env.EmitNudges(t.Context(), "testharness", "s1", "PostToolUse", "turn", []coach.Nudge{n, n})
	d := hookruntest.CoachGuide(t, dir)
	core := coach.Nudge{Kind: semconv.TermaNudgeKindCore, Text: "Core", GuideID: d.ID, GuideVersion: d.Version, GuideSource: d.Source}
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
			if _, ok := attrs[semconv.TermaNudgeHabitIDKey]; ok {
				t.Error("unexpected habit_id")
			}
		}
		for k, want := range map[string]string{
			semconv.GenAIMainAgentNameKey: "testharness",
			semconv.SessionIDKey:          "s1",
			semconv.TermaHookEventKey:     hook,
			semconv.TermaTurnIDKey:        turn,
			semconv.TermaNudgeKindKey:     wantNudge.Kind,
			semconv.TermaNudgeToolKey:     wantNudge.Tool,
			semconv.TermaNudgeHabitIDKey:  wantNudge.HabitID,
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
