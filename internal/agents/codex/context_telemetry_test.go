package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestCodexHistoryContextWindowCompactionSkillsBytesAndSources(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "rollout-main.jsonl")
	mainLines := []string{
		`{"timestamp":"2026-10-01T10:00:00Z","type":"session_meta","payload":{"id":"11111111-1111-1111-1111-111111111111","cwd":"/work/a","originator":"codex_cli_rs","cli_version":"0.115.0","model_auto_compact_token_limit":200000}}`,
		`{"timestamp":"2026-10-01T10:00:01Z","type":"turn_context","payload":{"turn_id":"turn-1","cwd":"/work/a","model":"gpt-5.4","effort":"high"}}`,
		`{"timestamp":"2026-10-01T10:00:02Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1","model_context_window":272000}}`,
		`{"timestamp":"2026-10-01T10:00:03Z","type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"<skills_instructions><skill><name>codex-review</name></skill></skills_instructions>"}]}}`,
		`{"timestamp":"2026-10-01T10:00:04Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"check main.go"}]}}`,
		`{"timestamp":"2026-10-01T10:00:05Z","type":"response_item","payload":{"type":"function_call","call_id":"call-1","name":"read_file","arguments":"{\"path\":\"/work/a/.codex/skills/deploy-ops/SKILL.md\"}"}}`,
		`{"timestamp":"2026-10-01T10:00:06Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-1","output":"skill body text"}}`,
		`{"timestamp":"2026-10-01T10:00:07Z","type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":272000,"total_token_usage":{"input_tokens":5000,"output_tokens":200,"total_tokens":5200},"last_token_usage":{"input_tokens":5000,"output_tokens":200,"total_tokens":5200}}}}`,
		`{"timestamp":"2026-10-01T10:00:08Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"turn-1","started_at_ms":1790848808000,"completed_at_ms":1790848809500,"item":{"type":"ContextCompaction","id":"cmp-1","trigger":"auto","pre_tokens":210000,"post_tokens":18000}}}`,
		`{"timestamp":"2026-10-01T10:00:09Z","type":"compacted","payload":{"message":"SUMMARY_AFTER_COMPACT"}}`,
		`{"timestamp":"2026-10-01T10:00:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":23000,"output_tokens":300,"total_tokens":23300},"last_token_usage":{"input_tokens":18000,"output_tokens":100,"total_tokens":18100}}}}`,
	}
	if err := os.WriteFile(mainPath, []byte(strings.Join(mainLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "codex", SessionID: "11111111-1111-1111-1111-111111111111", Path: mainPath,
	}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(segs) != 1 {
		t.Fatalf("got %d segments, want 1", len(segs))
	}
	filter := relay.NewContentFilter([]shape.Capturer{Agent{}})
	cloned := proto.CloneOf(segs[0].NativeLogs)
	if _, unclass := filter.FilterLogs(cloned, false, false); len(unclass) != 0 {
		t.Fatalf("unclassified keys: %v", unclass)
	}

	var calls []*logspb.LogRecord
	var toolRes *logspb.LogRecord
	for _, lr := range segs[0].NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
		switch codexAttrStr(lr.Attributes, "event.name") {
		case "codex.sse_event":
			calls = append(calls, lr)
		case "codex.tool_result":
			toolRes = lr
		}
	}
	if len(calls) != 2 {
		t.Fatalf("got %d sse_event records, want 2", len(calls))
	}
	if codexAttrInt(calls[0].Attributes, semconv.TermaContextWindowSizeKey) != 272000 ||
		codexAttrInt(calls[0].Attributes, semconv.TermaCompactionThresholdKey) != 200000 ||
		codexAttrStr(calls[0].Attributes, semconv.TermaModelCallCategoryKey) != "" ||
		codexAttrInt(calls[0].Attributes, semconv.TermaContextBreakdownSystemBytesKey) <= 0 ||
		codexAttrInt(calls[0].Attributes, semconv.TermaContextBreakdownFilesBytesKey) <= 0 {
		t.Fatalf("first model call missing context/byte attrs")
	}
	if codexAttrInt(calls[1].Attributes, semconv.TermaContextBreakdownSummaryBytesKey) != int64(len("SUMMARY_AFTER_COMPACT")) ||
		codexAttrInt(calls[1].Attributes, semconv.TermaContextBreakdownFilesBytesKey) != 0 {
		t.Fatalf("second model call bytes not reset/seeded after compaction")
	}
	if toolRes == nil || codexAttrStr(toolRes.Attributes, semconv.TermaSkillNameKey) != "deploy-ops" {
		t.Fatalf("tool_result missing terma.skill.name=deploy-ops")
	}

	var compRecs int
	skills := map[string]string{}
	for _, lr := range segs[0].SupplementalLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
		switch lr.EventName {
		case semconv.TermaCompactionEvent:
			compRecs++
			if codexAttrStr(lr.Attributes, semconv.TermaCompactionTriggerKey) != semconv.TermaCompactionTriggerAuto ||
				codexAttrInt(lr.Attributes, semconv.TermaCompactionPreTokensKey) != 210000 ||
				codexAttrInt(lr.Attributes, semconv.TermaCompactionPostTokensKey) != 18000 ||
				codexAttrInt(lr.Attributes, semconv.TermaContextWindowSizeKey) != 272000 ||
				codexAttrStr(lr.Attributes, semconv.TermaCompactionItemIDKey) != "cmp-1" {
				t.Errorf("unexpected compaction attrs")
			}
		case semconv.TermaSkillLoadedEvent:
			skills[codexAttrStr(lr.Attributes, semconv.TermaSkillNameKey)] = codexAttrStr(lr.Attributes, semconv.TermaSkillSourceKey)
		}
	}
	if compRecs != 1 {
		t.Errorf("compaction events = %d, want 1 (deduped in turn)", compRecs)
	}
	if skills["codex-review"] != semconv.TermaSkillSourcePrompt || skills["deploy-ops"] != semconv.TermaSkillSourceTool {
		t.Errorf("skills = %v", skills)
	}

	subPath := filepath.Join(dir, "rollout-sub.jsonl")
	subLines := []string{
		`{"timestamp":"2026-10-01T10:00:00Z","type":"session_meta","payload":{"id":"22222222-2222-2222-2222-222222222222","cwd":"/work/a","source":{"subagent":{"thread_spawn":{"parent_thread_id":"11111111-1111-1111-1111-111111111111","depth":1,"agent_nickname":"explorer","agent_path":"/root/explorer"}}}}}`,
		`{"timestamp":"2026-10-01T10:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120},"last_token_usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120}}}}`,
	}
	if err := os.WriteFile(subPath, []byte(strings.Join(subLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var subSegs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "codex", SessionID: "22222222-2222-2222-2222-222222222222", Path: subPath,
	}, agents.HistoryReadOptions{}, func(seg agents.HistorySegment) error {
		subSegs = append(subSegs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	subRecs := subSegs[0].NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords
	if codexAttrStr(subRecs[0].Attributes, semconv.TermaSessionParentIDKey) != "11111111-1111-1111-1111-111111111111" ||
		!codexAttrBool(subRecs[1].Attributes, semconv.TermaAgentIsSubagentKey) ||
		codexAttrStr(subRecs[1].Attributes, semconv.GenAIAgentNameKey) != "explorer" ||
		codexAttrStr(subRecs[1].Attributes, semconv.TermaAgentTypeKey) != "explorer" ||
		codexAttrStr(subRecs[1].Attributes, semconv.TermaAgentPathKey) != "/root/explorer" {
		t.Fatalf("subagent rollout missing identity attrs")
	}

	auxPath := filepath.Join(dir, "rollout-aux.jsonl")
	auxLines := []string{
		`{"timestamp":"2026-10-01T10:00:00Z","type":"session_meta","payload":{"id":"33333333-3333-3333-3333-333333333333","cwd":"/work/a","source":{"subagent":"memory_consolidation"}}}`,
		`{"timestamp":"2026-10-01T10:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60},"last_token_usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}}`,
	}
	if err := os.WriteFile(auxPath, []byte(strings.Join(auxLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var auxSegs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "codex", SessionID: "33333333-3333-3333-3333-333333333333", Path: auxPath,
	}, agents.HistoryReadOptions{}, func(seg agents.HistorySegment) error {
		auxSegs = append(auxSegs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	auxCall := auxSegs[0].NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords[1]
	if codexAttrStr(auxCall.Attributes, semconv.TermaModelCallCategoryKey) != "auxiliary" {
		t.Fatalf("auxiliary rollout missing terma.model_call.category=auxiliary")
	}
}

func TestCodexTwoTurnSystemBytesNotAccumulated(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	devText := "You are Codex."
	rollout := filepath.Join(dir, "rollout-two-turns.jsonl")
	lines := []string{
		`{"timestamp":"2026-10-01T10:00:00Z","type":"session_meta","payload":{"id":"44444444-4444-4444-4444-444444444444","cwd":"/work/a","originator":"codex_cli_rs"}}`,
		`{"timestamp":"2026-10-01T10:00:01Z","type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"` + devText + `"}]}}`,
		`{"timestamp":"2026-10-01T10:00:02Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>turn1</environment_context>"}]}}`,
		`{"timestamp":"2026-10-01T10:00:03Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"first turn"}]}}`,
		`{"timestamp":"2026-10-01T10:00:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":10,"total_tokens":110},"last_token_usage":{"input_tokens":100,"output_tokens":10,"total_tokens":110}}}}`,
		`{"timestamp":"2026-10-01T10:00:05Z","type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"` + devText + `"}]}}`,
		`{"timestamp":"2026-10-01T10:00:06Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>turn2</environment_context>"}]}}`,
		`{"timestamp":"2026-10-01T10:00:07Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"second turn"}]}}`,
		`{"timestamp":"2026-10-01T10:00:08Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":220,"output_tokens":20,"total_tokens":240},"last_token_usage":{"input_tokens":120,"output_tokens":10,"total_tokens":130}}}}`,
	}
	if err := os.WriteFile(rollout, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "codex", SessionID: "44444444-4444-4444-4444-444444444444", Path: rollout,
	}, agents.HistoryReadOptions{}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var calls []*logspb.LogRecord
	for _, lr := range segs[0].NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
		if codexAttrStr(lr.Attributes, "event.name") == "codex.sse_event" {
			calls = append(calls, lr)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("got %d calls, want 2", len(calls))
	}
	wantSys := int64(len(devText))
	for i, call := range calls {
		if got := codexAttrInt(call.Attributes, semconv.TermaContextBreakdownSystemBytesKey); got != wantSys {
			t.Fatalf("turn %d system_bytes = %d, want %d", i+1, got, wantSys)
		}
	}
}

func TestCodexRealRolloutCompactionOrderDeduped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rollout := filepath.Join(dir, "rollout-real-compact.jsonl")
	lines := []string{
		`{"timestamp":"2026-10-01T10:00:00.000Z","type":"session_meta","payload":{"id":"55555555-5555-5555-5555-555555555555","cwd":"/work/a","originator":"codex_cli_rs"}}`,
		`{"timestamp":"2026-10-01T10:00:00.100Z","type":"turn_context","payload":{"turn_id":"turn-1","cwd":"/work/a","model":"gpt-5.4","model_context_window":272000}}`,
		`{"timestamp":"2026-10-01T10:00:01.000Z","type":"compacted","payload":{"message":"COMPACTED_SUMMARY_BODY","trigger":"auto","pre_tokens":205000,"post_tokens":14000}}`,
		`{"timestamp":"2026-10-01T10:00:01.008Z","type":"event_msg","payload":{"type":"item_completed","started_at_ms":1000,"completed_at_ms":1008,"item":{"type":"ContextCompaction","id":"rs_cmp_real"}}}`,
		`{"timestamp":"2026-10-01T10:00:01.009Z","type":"event_msg","payload":{"type":"context_compacted","trigger":"auto"}}`,
		`{"timestamp":"2026-10-01T10:00:02.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":14500,"output_tokens":50,"total_tokens":14550},"last_token_usage":{"input_tokens":14500,"output_tokens":50,"total_tokens":14550}}}}`,
	}
	if err := os.WriteFile(rollout, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "codex", SessionID: "55555555-5555-5555-5555-555555555555", Path: rollout,
	}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var comps []*logspb.LogRecord
	for _, seg := range segs {
		if seg.SupplementalLogs == nil {
			continue
		}
		for _, lr := range seg.SupplementalLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
			if lr.EventName == semconv.TermaCompactionEvent {
				comps = append(comps, lr)
			}
		}
	}
	if len(comps) != 1 {
		t.Fatalf("compaction records = %d, want 1", len(comps))
	}
	if got := codexAttrStr(comps[0].Attributes, semconv.TermaCompactionItemIDKey); got != "rs_cmp_real" {
		t.Errorf("compaction item_id = %q, want rs_cmp_real", got)
	}
	if got := codexAttrInt(comps[0].Attributes, semconv.TermaCompactionPreTokensKey); got != 205000 {
		t.Errorf("compaction pre_tokens = %d, want 205000", got)
	}
	var calls []*logspb.LogRecord
	for _, lr := range segs[0].NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
		if codexAttrStr(lr.Attributes, "event.name") == "codex.sse_event" {
			calls = append(calls, lr)
		}
	}
	if len(calls) != 1 || codexAttrInt(calls[0].Attributes, semconv.TermaContextBreakdownSummaryBytesKey) != int64(len("COMPACTED_SUMMARY_BODY")) {
		t.Fatalf("post-compaction call missing summary bytes: %+v", calls)
	}
}

func TestCodexCompactionWithInterleavedTokenCountDeduped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rollout := filepath.Join(dir, "rollout-interleaved-compact.jsonl")
	lines := []string{
		`{"timestamp":"2026-10-01T10:00:00.000Z","type":"session_meta","payload":{"id":"66666666-6666-6666-6666-666666666666","cwd":"/work/a","originator":"codex_cli_rs"}}`,
		`{"timestamp":"2026-10-01T10:00:00.100Z","type":"turn_context","payload":{"turn_id":"turn-1","cwd":"/work/a","model":"gpt-5.4","model_context_window":272000}}`,
		`{"timestamp":"2026-10-01T10:00:01.000Z","type":"compacted","payload":{"message":"COMPACTED_SUMMARY_BODY","trigger":"auto","pre_tokens":205000,"post_tokens":14000}}`,
		`{"timestamp":"2026-10-01T10:00:01.004Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":14500,"output_tokens":50,"total_tokens":14550},"last_token_usage":{"input_tokens":14500,"output_tokens":50,"total_tokens":14550}}}}`,
		`{"timestamp":"2026-10-01T10:00:01.008Z","type":"event_msg","payload":{"type":"item_completed","started_at_ms":1000,"completed_at_ms":1008,"item":{"type":"ContextCompaction","id":"rs_cmp_real"}}}`,
		`{"timestamp":"2026-10-01T10:00:01.009Z","type":"event_msg","payload":{"type":"context_compacted","trigger":"auto"}}`,
	}
	if err := os.WriteFile(rollout, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "codex", SessionID: "66666666-6666-6666-6666-666666666666", Path: rollout,
	}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var comps []*logspb.LogRecord
	for _, seg := range segs {
		if seg.SupplementalLogs == nil {
			continue
		}
		for _, lr := range seg.SupplementalLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
			if lr.EventName == semconv.TermaCompactionEvent {
				comps = append(comps, lr)
			}
		}
	}
	if len(comps) != 1 {
		t.Fatalf("compaction records = %d, want 1", len(comps))
	}
	if got := codexAttrStr(comps[0].Attributes, semconv.TermaCompactionItemIDKey); got != "rs_cmp_real" {
		t.Errorf("compaction item_id = %q, want rs_cmp_real", got)
	}
}

func TestCodexDesktopActivityDedupesCompactionWithoutTurnID(t *testing.T) {
	t.Parallel()
	var cursor desktopCursor
	admits := func(string) bool { return true }
	l1 := []byte(`{"timestamp":"2026-11-20T10:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"ContextCompaction","id":"cmp-1","trigger":"auto","pre_tokens":150000,"post_tokens":20000}}}`)
	l2 := []byte(`{"timestamp":"2026-11-20T10:00:01Z","type":"event_msg","payload":{"type":"context_compacted","trigger":"auto","pre_tokens":150000,"post_tokens":20000}}`)
	u1 := []byte(`{"timestamp":"2026-11-20T10:01:00Z","type":"event_msg","payload":{"type":"user_message","message":"next turn"}}`)
	l3 := []byte(`{"timestamp":"2026-11-20T10:02:00Z","type":"event_msg","payload":{"type":"context_compacted","trigger":"manual","pre_tokens":160000,"post_tokens":25000}}`)

	a1, ok1 := codexDesktopActivityFrom(l1, &cursor, "sess-1", admits)
	if !ok1 || a1.Kind != "compaction" || a1.ID != "cmp-1" {
		t.Fatalf("first compaction = %+v (%v), want cmp-1", a1, ok1)
	}
	if a2, ok2 := codexDesktopActivityFrom(l2, &cursor, "sess-1", admits); ok2 {
		t.Fatalf("duplicate context_compacted without turn_id was not deduplicated: %+v", a2)
	}
	codexDesktopActivityFrom(u1, &cursor, "sess-1", admits)
	a3, ok3 := codexDesktopActivityFrom(l3, &cursor, "sess-1", admits)
	if !ok3 || a3.Kind != "compaction" {
		t.Fatalf("next-turn compaction = %+v (%v), want emitted", a3, ok3)
	}
}

func codexAttrStr(attrs []*commonpb.KeyValue, key string) string {
	for _, kv := range attrs {
		if kv.GetKey() == key {
			return kv.GetValue().GetStringValue()
		}
	}
	return ""
}

func codexAttrInt(attrs []*commonpb.KeyValue, key string) int64 {
	for _, kv := range attrs {
		if kv.GetKey() == key {
			return kv.GetValue().GetIntValue()
		}
	}
	return -1
}

func codexAttrBool(attrs []*commonpb.KeyValue, key string) bool {
	for _, kv := range attrs {
		if kv.GetKey() == key {
			b, ok := kv.GetValue().GetValue().(*commonpb.AnyValue_BoolValue)
			return ok && b.BoolValue
		}
	}
	return false
}
