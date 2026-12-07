package copilot

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func cpKVMap(kvs []*commonpb.KeyValue) map[string]*commonpb.AnyValue {
	out := make(map[string]*commonpb.AnyValue, len(kvs))
	for _, kv := range kvs {
		out[kv.Key] = kv.Value
	}
	return out
}

func cpAllSpans(segs []agents.HistorySegment) []*tracepb.Span {
	var out []*tracepb.Span
	for _, seg := range segs {
		out = append(out, fxSpans(seg)...)
	}
	return out
}

func cpAllLogs(segs []agents.HistorySegment) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, seg := range segs {
		out = append(out, fxLogs(seg)...)
	}
	return out
}

func TestCopilotContextTelemetryHistory(t *testing.T) {
	home := fxHome(t)
	cwd := t.TempDir()

	j := (&fxJournal{}).
		ev("session.start", map[string]any{
			"sessionId":           fxSession,
			"copilotVersion":      "1.0.120",
			"producer":            "copilot-agent",
			"selectedModel":       "claude-sonnet-4",
			"contextWindow":       200000,
			"compactionThreshold": 160000,
			"context":             map[string]any{"cwd": cwd},
		}).
		git(cwd, "acme/app", "github.com").
		user("i1", "p1", "<skill><name>prompt-skill</name></skill>\nRead repo skill and delegate").
		turn("i1").
		usage(fxSession, 1, "call-1", "user", 1000, 120).
		reply("i1", "p1", "call-1", "Loading skills and reading file.", []map[string]any{
			{"toolCallId": "tc-read", "name": "view_file", "arguments": map[string]any{"path": "/repo/.agents/skills/deploy/SKILL.md"}},
			{"toolCallId": "tc-sub", "name": "task", "arguments": map[string]any{"agent_type": "researcher"}},
		}).
		ev("skill.invoked", map[string]any{"name": "explicit-skill", "toolCallId": "tc-skill"}).
		tool("tc-read", "view_file", map[string]any{"path": "/repo/.agents/skills/deploy/SKILL.md"}, map[string]any{
			"success": true,
			"result":  map[string]any{"content": "deploy instructions body"},
		}).
		ev("tool.execution_start", map[string]any{"toolCallId": "tc-sub", "toolName": "task", "arguments": map[string]any{"agent_type": "researcher"}}).
		ev("subagent.started", map[string]any{"toolCallId": "tc-sub", "agentName": "researcher", "agentDisplayName": "Researcher"}).
		ev("user.message", map[string]any{"content": "Subagent prompt text", "parentToolCallId": "tc-sub", "interactionId": "i1"}).
		usage(fxSession, 2, "call-sub-1", "agent", 400, 50, func(m map[string]any) {
			m["data"].(map[string]any)["parentToolCallId"] = "tc-sub"
		}).
		reply("i1", "", "call-sub-1", "Subagent answer", nil, func(m map[string]any) {
			m["data"].(map[string]any)["parentToolCallId"] = "tc-sub"
		}).
		ev("subagent.completed", map[string]any{"toolCallId": "tc-sub"}).
		ev("tool.execution_complete", map[string]any{"toolCallId": "tc-sub", "success": true, "result": map[string]any{"content": "subagent done"}}).
		ev("session.compaction_start", map[string]any{"contextWindow": 200000, "compactionThreshold": 160000}).
		ev("session.usage_record", map[string]any{
			"apiCallIdFromUsageId": true,
			"usage": map[string]any{
				"accounting":      map[string]any{"sourceSessionId": fxSession, "sequence": 3, "usageId": "call-compact"},
				"model":           "claude-sonnet-4",
				"initiator":       "agent",
				"interactionType": "conversation-compaction",
				"inputTokens":     50000,
				"outputTokens":    1500,
				"duration":        500,
				"cost":            0.5,
			},
		}).
		ev("session.compaction_complete", map[string]any{
			"trigger":             "auto",
			"preTokens":           165000,
			"postTokens":          22000,
			"contextWindow":       200000,
			"compactionThreshold": 160000,
			"summary":             "Compacted conversation summary.",
		}).
		user("i2", "p2", "Continue after compaction").
		turn("i2").
		usage(fxSession, 4, "call-2", "user", 23000, 100).
		reply("i2", "p2", "call-2", "Done after compaction.", nil)

	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil {
		t.Fatalf("fxRead: %v", err)
	}

	var mainBefore, mainAfter, subSpan, compactAuxSpan, readToolSpan *tracepb.Span
	for _, sp := range cpAllSpans(segs) {
		attrs := cpKVMap(sp.Attributes)
		op := attrs["gen_ai.operation.name"].GetStringValue()
		switch {
		case op == "chat" && attrs[semconv.TermaModelCallCategoryKey].GetStringValue() == "auxiliary":
			compactAuxSpan = sp
		case op == "chat" && attrs[semconv.TermaAgentIsSubagentKey].GetBoolValue():
			subSpan = sp
		case op == "chat" && sp.Name == "chat claude-sonnet-4":
			if mainBefore == nil {
				mainBefore = sp
			} else {
				mainAfter = sp
			}
		case op == "execute_tool" && attrs[semconv.GenAIToolNameKey].GetStringValue() == "view_file":
			readToolSpan = sp
		}
	}

	if mainBefore == nil || mainAfter == nil {
		t.Fatalf("expected two main chat spans (before/after compaction), got before=%v after=%v", mainBefore != nil, mainAfter != nil)
	}
	beforeAttrs := cpKVMap(mainBefore.Attributes)
	if got := beforeAttrs[semconv.TermaContextWindowSizeKey].GetIntValue(); got != 200000 {
		t.Fatalf("mainBefore context_window = %d, want 200000", got)
	}
	if got := beforeAttrs[semconv.TermaCompactionThresholdKey].GetIntValue(); got != 160000 {
		t.Fatalf("mainBefore compaction_threshold = %d, want 160000", got)
	}
	if _, ok := beforeAttrs[semconv.TermaModelCallCategoryKey]; ok {
		t.Fatalf("mainBefore model_call.category = %q, want omitted", beforeAttrs[semconv.TermaModelCallCategoryKey].GetStringValue())
	}
	if got := beforeAttrs[semconv.TermaContextBreakdownMessagesBytesKey].GetIntValue(); got <= 0 {
		t.Fatalf("mainBefore messages_bytes = %d, want > 0", got)
	}
	if _, ok := beforeAttrs[semconv.TermaAgentIsSubagentKey]; ok {
		t.Fatalf("main chat span must not be marked is_subagent")
	}

	afterAttrs := cpKVMap(mainAfter.Attributes)
	if got := afterAttrs[semconv.TermaContextBreakdownSummaryBytesKey].GetIntValue(); got != int64(len("Compacted conversation summary.")) {
		t.Fatalf("mainAfter summary_bytes = %d, want %d", got, len("Compacted conversation summary."))
	}
	if got := afterAttrs[semconv.TermaContextBreakdownFilesBytesKey].GetIntValue(); got != 0 {
		t.Fatalf("mainAfter files_bytes = %d, want 0 after compaction reset", got)
	}

	if subSpan == nil {
		t.Fatalf("expected subagent chat span")
	}
	subAttrs := cpKVMap(subSpan.Attributes)
	if got := subAttrs[semconv.TermaAgentIDKey].GetStringValue(); got != "tc-sub" {
		t.Fatalf("subSpan agent.id = %q, want tc-sub", got)
	}
	if got := subAttrs[semconv.GenAIAgentNameKey].GetStringValue(); got != "researcher" {
		t.Fatalf("subSpan agent.name = %q, want researcher", got)
	}
	if got := subAttrs[semconv.TermaAgentTypeKey].GetStringValue(); got != "researcher" {
		t.Fatalf("subSpan agent.type = %q, want researcher", got)
	}
	if got := subAttrs[semconv.TermaContextBreakdownMessagesBytesKey].GetIntValue(); got <= 0 {
		t.Fatalf("subSpan messages_bytes = %d, want > 0", got)
	}

	if compactAuxSpan == nil {
		t.Fatalf("expected auxiliary chat span for conversation-compaction")
	}
	auxAttrs := cpKVMap(compactAuxSpan.Attributes)
	if _, ok := auxAttrs[semconv.TermaContextBreakdownMessagesBytesKey]; ok {
		t.Fatalf("auxiliary compaction call must not carry main agent byte counters")
	}
	var foundRootCost bool
	for _, sp := range cpAllSpans(segs) {
		if sp.Name != "invoke_agent" {
			continue
		}
		var interactionID string
		for _, ev := range sp.Events {
			if ev.Name == "github.copilot.user.message" {
				interactionID = cpKVMap(ev.Attributes)["github.copilot.user.message.interaction_id"].GetStringValue()
			}
		}
		if interactionID == "i1" {
			attrs := cpKVMap(sp.Attributes)
			if got := attrs["github.copilot.cost"].GetDoubleValue(); got != 2.5 {
				t.Fatalf("interaction i1 github.copilot.cost = %v, want 2.5 (2.0 main + 0.5 compaction)", got)
			}
			foundRootCost = true
		}
	}
	if !foundRootCost {
		t.Fatalf("missing invoke_agent span for interaction i1")
	}

	if readToolSpan == nil {
		t.Fatalf("expected view_file tool span")
	}
	readAttrs := cpKVMap(readToolSpan.Attributes)
	if got := readAttrs[semconv.TermaSkillNameKey].GetStringValue(); got != "deploy" {
		t.Fatalf("readToolSpan skill.name = %q, want deploy", got)
	}
	if got := readAttrs[semconv.TermaSkillSourceKey].GetStringValue(); got != semconv.TermaSkillSourceTool {
		t.Fatalf("readToolSpan skill.source = %q, want tool", got)
	}

	var compactionLog *logspb.LogRecord
	skills := map[string]string{}
	for _, lr := range cpAllLogs(segs) {
		attrs := cpKVMap(lr.Attributes)
		switch lr.EventName {
		case semconv.TermaCompactionEvent:
			compactionLog = lr
		case semconv.TermaSkillLoadedEvent:
			skills[attrs[semconv.TermaSkillNameKey].GetStringValue()] = attrs[semconv.TermaSkillSourceKey].GetStringValue()
		}
	}
	if compactionLog == nil {
		t.Fatalf("expected terma.compaction log record")
	}
	compAttrs := cpKVMap(compactionLog.Attributes)
	if got := compAttrs[semconv.TermaCompactionPreTokensKey].GetIntValue(); got != 165000 {
		t.Fatalf("compaction pre_tokens = %d, want 165000", got)
	}
	if got := compAttrs[semconv.TermaCompactionPostTokensKey].GetIntValue(); got != 22000 {
		t.Fatalf("compaction post_tokens = %d, want 22000", got)
	}
	if got := compAttrs[semconv.TermaCompactionTriggerKey].GetStringValue(); got != semconv.TermaCompactionTriggerAuto {
		t.Fatalf("compaction trigger = %q, want auto", got)
	}
	if skills["prompt-skill"] != semconv.TermaSkillSourcePrompt {
		t.Fatalf("skills = %v, want prompt-skill=prompt", skills)
	}
	if skills["explicit-skill"] != semconv.TermaSkillSourceTool {
		t.Fatalf("skills = %v, want explicit-skill=tool", skills)
	}
	if skills["deploy"] != semconv.TermaSkillSourceTool {
		t.Fatalf("skills = %v, want deploy=tool", skills)
	}
}

func TestCopilotContextWindowAbsentWhenUnknown(t *testing.T) {
	home := fxHome(t)
	cwd := t.TempDir()
	fxWrite(t, home, fxSession, fxBasic(cwd), map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil {
		t.Fatalf("fxRead: %v", err)
	}
	for _, sp := range cpAllSpans(segs) {
		attrs := cpKVMap(sp.Attributes)
		if _, ok := attrs[semconv.TermaContextWindowSizeKey]; ok {
			t.Fatalf("unexpected context_window on span when absent in journal")
		}
		if _, ok := attrs[semconv.TermaCompactionThresholdKey]; ok {
			t.Fatalf("unexpected compaction_threshold on span when absent in journal")
		}
	}
}

func TestCopilotLivePostToolUseSkillLoad(t *testing.T) {
	t.Parallel()
	root, stateDir, sp := hookruntest.Project(t)
	rest := `"tool_name":"view_file","tool_input":{"path":"` + hookruntest.InJSON(filepath.Join(root, ".agents", "skills", "release", "SKILL.md")) + `"},"tool_result":{"result_type":"success","text_result_for_llm":"ok"}`
	env := hookrun.Env{
		StateDir: stateDir,
		Now:      time.Now(),
		Cwd:      root,
		Policy:   hookruntest.Admitting(root),
		Stdin:    strings.NewReader(payload("PostToolUse", root, rest)),
		Spool:    sp,
		Version:  "test",
	}
	if err := postToolUse(context.Background(), env); err != nil {
		t.Fatalf("postToolUse: %v", err)
	}
	skillEvents := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaSkillLoadedEvent)
	if len(skillEvents) != 1 {
		t.Fatalf("expected 1 terma.skill.loaded event, got %d", len(skillEvents))
	}
	if got := skillEvents[0].Attrs[semconv.TermaSkillNameKey]; got != "release" {
		t.Fatalf("skill.name = %v, want release", got)
	}
	if got := skillEvents[0].Attrs[semconv.TermaSkillSourceKey]; got != semconv.TermaSkillSourceTool {
		t.Fatalf("skill.source = %v, want tool", got)
	}
}

func TestCopilotTwoTurnSyntheticUserNotInSystemBytes(t *testing.T) {
	home := fxHome(t)
	cwd := t.TempDir()
	j := (&fxJournal{}).
		ev("session.start", map[string]any{
			"sessionId":      fxSession,
			"copilotVersion": "1.0.120",
			"producer":       "copilot-agent",
			"selectedModel":  "claude-sonnet-4",
			"context":        map[string]any{"cwd": cwd},
		}).
		git(cwd, "acme/app", "github.com").
		ev("user.message", map[string]any{"interactionId": "i1", "content": "autopilot turn 1", "agentAuthored": true}).
		turn("i1").
		usage(fxSession, 1, "call-1", "agent", 200, 30).
		reply("i1", "", "call-1", "reply 1", nil).
		ev("user.message", map[string]any{"interactionId": "i2", "content": "autopilot turn 2", "isAutopilotContinuation": true}).
		turn("i2").
		usage(fxSession, 2, "call-2", "agent", 300, 40).
		reply("i2", "", "call-2", "reply 2", nil)

	fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": cwd})
	segs, err := fxRead(t, fxSession)
	if err != nil {
		t.Fatalf("fxRead: %v", err)
	}
	var chats int
	for _, sp := range cpAllSpans(segs) {
		attrs := cpKVMap(sp.Attributes)
		if attrs["gen_ai.operation.name"].GetStringValue() != "chat" {
			continue
		}
		chats++
		if got := attrs[semconv.TermaContextBreakdownSystemBytesKey].GetIntValue(); got != 0 {
			t.Fatalf("chat %d system_bytes = %d, want 0", chats, got)
		}
		if got := attrs[semconv.TermaContextBreakdownMessagesBytesKey].GetIntValue(); got <= 0 {
			t.Fatalf("chat %d messages_bytes = %d, want > 0", chats, got)
		}
	}
	if chats != 2 {
		t.Fatalf("chat spans = %d, want 2", chats)
	}
}
