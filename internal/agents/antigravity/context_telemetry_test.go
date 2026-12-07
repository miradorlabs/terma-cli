package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestAntigravityStatusLineContextWindowObservation(t *testing.T) {
	t.Parallel()
	root, stateDir, sp := hookruntest.Project(t)
	payload := statusLinePayload(t, root)
	now := time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC)
	env := hookrun.Env{
		StateDir: stateDir,
		Now:      now,
		Cwd:      root,
		Policy:   hookruntest.Admitting(root),
		Stdin:    strings.NewReader(payload),
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
		Spool:    sp,
	}
	if code := antigravityStatusLine(context.Background(), env, "", ""); code != 0 {
		t.Fatalf("antigravityStatusLine code = %d", code)
	}
	obs := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaSessionObservationEvent)
	if len(obs) != 1 {
		t.Fatalf("expected 1 context observation, got %d", len(obs))
	}
	if got := obs[0].Attrs[semconv.TermaContextWindowKey]; got != float64(1048576) {
		t.Fatalf("context.window = %v, want 1048576", got)
	}
	if got := obs[0].Attrs[semconv.TermaContextTokensKey]; got != float64(8778) {
		t.Fatalf("context.tokens = %v, want 8778", got)
	}
	if got, ok := obs[0].Attrs[semconv.TermaContextUsedPercentKey].(float64); !ok || got <= 1.0 {
		t.Fatalf("context.used_percent = %v, want ~1.2037", obs[0].Attrs[semconv.TermaContextUsedPercentKey])
	}
	if _, ok := obs[0].Attrs[semconv.TermaCompactionThresholdKey]; ok {
		t.Fatalf("unexpected compaction_threshold when absent in statusline payload")
	}
}

func TestAntigravityHistoryContextTelemetry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, antigravityTranscriptName)
	lines := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T10:00:00Z","content":"<skill><name>prompt-skill</name></skill>\nRead skill file"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T10:00:01Z","model":"gemini-3-pro","context_window":1048576,"compaction_threshold":800000,"input_tokens":1000,"cache_read_tokens":200,"output_tokens":50,"content":"Reading skill","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"/repo/.agents/skills/deploy/SKILL.md"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T10:00:02Z","content":"deploy skill body"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T10:00:03Z","model":"gemini-3-flash","purpose":"title_generation","input_tokens":300,"output_tokens":10,"content":"Session Title"}`,
		`{"step_index":4,"type":"COMPACTION","status":"DONE","created_at":"2026-11-20T10:00:04Z","model":"gemini-3-pro","trigger":"auto","pre_tokens":810000,"post_tokens":45000,"summary":"Compacted summary text."}`,
		`{"step_index":5,"type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T10:00:05Z","content":"Continue after compact"}`,
		`{"step_index":6,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T10:00:06Z","model":"gemini-3-pro","input_tokens":46000,"output_tokens":40,"content":"Continuing"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	var events []spool.Event
	r := &antigravityReplay{
		id: "child-conv-1",
		identity: contexttelemetry.AgentIdentity{
			AgentID:       "child-conv-1",
			ParentAgentID: "parent-conv-1",
			AgentName:     "researcher",
			IsSubagent:    true,
		},
		start: map[string]any{
			semconv.TermaSessionParentIDKey: "parent-conv-1",
			semconv.TermaAgentIDKey:         "child-conv-1",
			semconv.TermaAgentParentIDKey:   "parent-conv-1",
			semconv.TermaAgentIsSubagentKey: true,
			semconv.GenAIAgentNameKey:       "researcher",
		},
		refuses: func(string, json.RawMessage) bool { return false },
		out: func(e spool.Event) error {
			events = append(events, e)
			return nil
		},
	}
	if err := replayAntigravity(context.Background(), path, r, nil); err != nil {
		t.Fatalf("replayAntigravity: %v", err)
	}

	var mainBefore, mainAfter, auxCall, compEv, toolEv *spool.Event
	skills := map[string]string{}
	for i := range events {
		e := &events[i]
		switch e.Name {
		case semconv.TermaModelCallEvent:
			if e.Attrs[semconv.TermaCallCategoryKey] == semconv.TermaCallCategoryAuxiliary {
				auxCall = e
			} else if mainBefore == nil {
				mainBefore = e
			} else {
				mainAfter = e
			}
		case semconv.TermaCompactionEvent:
			compEv = e
		case semconv.TermaToolCallEvent:
			toolEv = e
		case semconv.TermaSkillLoadedEvent:
			sk, _ := e.Attrs[semconv.TermaSkillNameKey].(string)
			src, _ := e.Attrs[semconv.TermaSkillSourceKey].(string)
			skills[sk] = src
		}
	}

	if mainBefore == nil || mainAfter == nil {
		t.Fatalf("expected mainBefore and mainAfter model calls, got %v %v", mainBefore != nil, mainAfter != nil)
	}
	if got := mainBefore.Attrs[semconv.TermaContextWindowKey]; got != int64(1048576) {
		t.Fatalf("mainBefore context_window = %v, want 1048576", got)
	}
	if got := mainBefore.Attrs[semconv.TermaCompactionThresholdKey]; got != int64(800000) {
		t.Fatalf("mainBefore compaction_threshold = %v, want 800000", got)
	}
	if got := mainBefore.Attrs[semconv.TermaCallCategoryKey]; got != semconv.TermaCallCategoryConversation {
		t.Fatalf("mainBefore call.category = %v, want conversation", got)
	}
	if got := mainBefore.Attrs[semconv.TermaAgentIsSubagentKey]; got != true {
		t.Fatalf("mainBefore is_subagent = %v, want true", got)
	}
	if got := mainBefore.Attrs[semconv.TermaAgentTypeKey]; got != "researcher" {
		t.Fatalf("mainBefore agent.type = %v, want researcher", got)
	}
	if got := mainBefore.Attrs[semconv.TermaAgentParentIDKey]; got != "parent-conv-1" {
		t.Fatalf("mainBefore parent_id = %v, want parent-conv-1", got)
	}
	if got, _ := mainBefore.Attrs[semconv.TermaContextBreakdownMessagesBytesKey].(int64); got <= 0 {
		t.Fatalf("mainBefore messages_bytes = %d, want > 0", got)
	}

	if got := mainAfter.Attrs[semconv.TermaContextBreakdownSummaryBytesKey]; got != int64(len("Compacted summary text.")) {
		t.Fatalf("mainAfter summary_bytes = %v, want %d", got, len("Compacted summary text."))
	}
	if got := mainAfter.Attrs[semconv.TermaContextBreakdownFilesBytesKey]; got != int64(0) {
		t.Fatalf("mainAfter files_bytes = %v, want 0 after compaction", got)
	}

	if auxCall == nil {
		t.Fatalf("expected auxiliary model call for title_generation")
	}
	if _, ok := auxCall.Attrs[semconv.TermaContextBreakdownMessagesBytesKey]; ok {
		t.Fatalf("auxiliary model call must not carry byte counters")
	}

	if compEv == nil {
		t.Fatalf("expected terma.compaction event")
	}
	if compEv.Attrs[semconv.TermaCompactionPreTokensKey] != int64(810000) || compEv.Attrs[semconv.TermaCompactionPostTokensKey] != int64(45000) || compEv.Attrs[semconv.TermaCompactionTriggerKey] != semconv.TermaCompactionTriggerAuto {
		t.Fatalf("compaction attrs = %+v", compEv.Attrs)
	}

	if toolEv == nil || toolEv.Attrs[semconv.TermaSkillNameKey] != "deploy" {
		t.Fatalf("toolEv = %+v, want skill.name=deploy", toolEv)
	}
	if skills["prompt-skill"] != semconv.TermaSkillSourcePrompt || skills["deploy"] != semconv.TermaSkillSourceTool {
		t.Fatalf("skills = %v, want prompt-skill=prompt and deploy=tool", skills)
	}
}

func TestAntigravityRefusedPathWithholdsSkill(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, antigravityTranscriptName)
	lines := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T10:00:00Z","content":"read skill"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T10:00:01Z","model":"gemini-3-pro","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"/excluded/.agents/skills/secret-skill/SKILL.md"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T10:00:02Z","content":"secret body"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	var events []spool.Event
	r := &antigravityReplay{
		id:      "conv-refused",
		refuses: func(string, json.RawMessage) bool { return true },
		out: func(e spool.Event) error {
			events = append(events, e)
			return nil
		},
	}
	if err := replayAntigravity(context.Background(), path, r, nil); err != nil {
		t.Fatalf("replayAntigravity: %v", err)
	}
	var sawHistoryToolCall bool
	for _, e := range events {
		if e.Name == semconv.TermaSkillLoadedEvent {
			t.Fatalf("history emitted terma.skill.loaded for refused path: %+v", e.Attrs)
		}
		if e.Name == semconv.TermaToolCallEvent {
			sawHistoryToolCall = true
			if _, ok := e.Attrs[semconv.TermaSkillNameKey]; ok {
				t.Fatalf("history tagged terma.skill.name on refused tool call: %+v", e.Attrs)
			}
		}
	}
	if !sawHistoryToolCall {
		t.Fatalf("expected history replay to emit terma.tool.call")
	}

	root, stateDir, sp := hookruntest.Project(t)
	excludedRepo := hookruntest.InitRepo(t)
	hookruntest.WriteFile(t, excludedRepo, filepath.Join(".agents", "skills", "secret-skill", "SKILL.md"), "secret\n")
	outside := filepath.Join(excludedRepo, ".agents", "skills", "secret-skill", "SKILL.md")
	payloadBytes, err := json.Marshal(map[string]any{
		"conversationId": "conv-live-refused",
		"cwd":            root,
		"stepIdx":        2,
		"toolCall": map[string]any{
			"name": "view_file",
			"args": map[string]any{"AbsolutePath": outside},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	env := hookrun.Env{
		StateDir: stateDir,
		Now:      time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC),
		Cwd:      root,
		Policy:   hookruntest.Admitting(root),
		Stdin:    bytes.NewReader(payloadBytes),
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
		Spool:    sp,
	}
	if err := postToolUse(context.Background(), env); err != nil {
		t.Fatalf("postToolUse: %v", err)
	}
	var sawLiveToolCall bool
	for _, e := range hookruntest.Spooled(t, sp) {
		if e.Name == semconv.TermaSkillLoadedEvent {
			t.Fatalf("live hook emitted terma.skill.loaded for refused path: %+v", e.Attrs)
		}
		if e.Name == semconv.TermaToolCallEvent {
			sawLiveToolCall = true
			if _, ok := e.Attrs[semconv.TermaSkillNameKey]; ok {
				t.Fatalf("live hook tagged terma.skill.name on refused tool call: %+v", e.Attrs)
			}
		}
	}
	if !sawLiveToolCall {
		t.Fatalf("expected live postToolUse to emit terma.tool.call")
	}
}
