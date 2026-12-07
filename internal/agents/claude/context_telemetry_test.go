package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestClaudeHistoryContextWindowCompactionSkillsBytesAndIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "sess-ctx.jsonl")
	subDir := filepath.Join(dir, "sess-ctx", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	subPath := filepath.Join(subDir, "agent-sub42.jsonl")
	metaPath := filepath.Join(subDir, "agent-sub42.meta.json")
	if err := os.WriteFile(metaPath, []byte(`{"agentType":"Explore","parentAgentId":"main"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mainLines := []string{
		`{"type":"api-request","sessionId":"sess-ctx","id":"reqref-1","querySource":"repl_main_thread","params":{"model":"claude-opus-4-6[1m]","system":"SYSTEM_PROMPT_BYTES","tools":[{"name":"Read"}],"compaction_threshold":800000}}`,
		`{"type":"user","uuid":"u-meta","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:00Z","isMeta":true,"message":{"role":"user","content":"<command-name>review-pr</command-name><skill-format>true</skill-format> instructions"}}`,
		`{"type":"user","uuid":"u-1","promptId":"p-1","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:01Z","message":{"role":"user","content":"please check foo"}}`,
		`{"type":"assistant","uuid":"a-1","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:02Z","requestId":"req_1","requestRef":"reqref-1","message":{"id":"m1","role":"assistant","model":"claude-opus-4-6[1m]","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu-skill","name":"Skill","input":{"skill":"deploy-check"}},{"type":"tool_use","id":"tu-read","name":"Read","input":{"file_path":"/work/a/main.go"}}],"usage":{"input_tokens":1000,"output_tokens":50,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`,
		`{"type":"user","uuid":"u-tr","promptId":"p-1","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu-skill","content":"loaded skill"},{"type":"tool_result","tool_use_id":"tu-read","content":"package main\nfunc main(){}"}]}}`,
		`{"type":"assistant","uuid":"a-aux","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:04Z","requestId":"req_aux","querySource":"prompt_suggestion","message":{"id":"m_aux","role":"assistant","model":"claude-haiku-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"next prompt"}],"usage":{"input_tokens":50,"output_tokens":10}}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-1","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:05Z","compactMetadata":{"trigger":"auto","preTokens":180000,"postTokens":12000}}`,
		`{"type":"user","uuid":"u-sum","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:06Z","isCompactSummary":true,"message":{"role":"user","content":"COMPACT_SUMMARY_BODY"}}`,
		`{"type":"assistant","uuid":"a-2","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:07Z","requestId":"req_2","message":{"id":"m2","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":12500,"output_tokens":20}}}`,
	}
	subLines := []string{
		`{"type":"user","uuid":"su-1","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:02Z","message":{"role":"user","content":"subagent prompt"}}`,
		`{"type":"assistant","uuid":"sa-1","sessionId":"sess-ctx","cwd":"/work/a","timestamp":"2026-10-01T10:00:03Z","requestId":"req_sub1","message":{"id":"ms1","role":"assistant","model":"claude-haiku-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"subagent answer"}],"usage":{"input_tokens":200,"output_tokens":15}}}`,
	}
	if err := os.WriteFile(mainPath, []byte(strings.Join(mainLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subPath, []byte(strings.Join(subLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "claude", SessionID: "sess-ctx", Path: mainPath, ExtraPaths: []string{subPath},
	}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(segs) != 2 {
		t.Fatalf("got %d segments, want 2 (main + subagent)", len(segs))
	}

	filter := relay.NewContentFilter([]shape.Capturer{Agent{}})
	var apiReqs []*logspb.LogRecord
	var userPrompts int
	var skillToolResult *logspb.LogRecord
	for _, seg := range segs {
		if seg.NativeLogs != nil {
			cloned := proto.CloneOf(seg.NativeLogs)
			if _, unclass := filter.FilterLogs(cloned, false, false); len(unclass) != 0 {
				t.Fatalf("unclassified keys: %v", unclass)
			}
			for _, lr := range seg.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
				switch kvStr(lr.Attributes, "event.name") {
				case "api_request":
					apiReqs = append(apiReqs, lr)
				case "user_prompt":
					userPrompts++
				case "tool_result":
					if kvStr(lr.Attributes, "tool_name") == "Skill" {
						skillToolResult = lr
					}
				}
			}
		}
	}
	if userPrompts != 1 {
		t.Errorf("user_prompt count = %d, want 1 (isMeta, isCompactSummary, and subagent brief must not be user_prompt)", userPrompts)
	}
	if skillToolResult == nil || kvStr(skillToolResult.Attributes, semconv.TermaSkillNameKey) != "deploy-check" {
		t.Fatalf("Skill tool_result missing terma.skill.name=deploy-check: %+v", skillToolResult)
	}

	byReq := map[string]*logspb.LogRecord{}
	for _, lr := range apiReqs {
		byReq[kvStr(lr.Attributes, "request_id")] = lr
	}
	r1 := byReq["req_1"]
	if kvInt(r1.Attributes, semconv.TermaContextWindowSizeKey) != 1_000_000 {
		t.Errorf("req_1 context_window = %d, want 1000000", kvInt(r1.Attributes, semconv.TermaContextWindowSizeKey))
	}
	if kvInt(r1.Attributes, semconv.TermaCompactionThresholdKey) != 800_000 {
		t.Errorf("req_1 compaction_threshold = %d, want 800000", kvInt(r1.Attributes, semconv.TermaCompactionThresholdKey))
	}
	if kvStr(r1.Attributes, semconv.TermaModelCallCategoryKey) != "" {
		t.Errorf("req_1 model_call.category = %q, want omitted", kvStr(r1.Attributes, semconv.TermaModelCallCategoryKey))
	}
	if kvInt(r1.Attributes, semconv.TermaContextBreakdownSystemBytesKey) <= 0 || kvInt(r1.Attributes, semconv.TermaContextBreakdownMessagesBytesKey) <= 0 {
		t.Errorf("req_1 missing system/messages byte counters")
	}

	rAux := byReq["req_aux"]
	if kvStr(rAux.Attributes, semconv.TermaModelCallCategoryKey) != "auxiliary" {
		t.Errorf("req_aux category = %q, want auxiliary", kvStr(rAux.Attributes, semconv.TermaModelCallCategoryKey))
	}
	if kvInt(rAux.Attributes, semconv.TermaContextBreakdownMessagesBytesKey) != -1 {
		t.Errorf("auxiliary call should not attach main byte counters")
	}

	r2 := byReq["req_2"]
	if kvInt(r2.Attributes, semconv.TermaContextWindowSizeKey) != -1 {
		t.Errorf("req_2 context_window = %d, want omitted (-1) for bare model name", kvInt(r2.Attributes, semconv.TermaContextWindowSizeKey))
	}
	if kvInt(r2.Attributes, semconv.TermaContextBreakdownSummaryBytesKey) != int64(len("COMPACT_SUMMARY_BODY")) {
		t.Errorf("req_2 summary_bytes = %d, want %d", kvInt(r2.Attributes, semconv.TermaContextBreakdownSummaryBytesKey), len("COMPACT_SUMMARY_BODY"))
	}
	if kvInt(r2.Attributes, semconv.TermaContextBreakdownMessagesBytesKey) != 0 || kvInt(r2.Attributes, semconv.TermaContextBreakdownFilesBytesKey) != 0 {
		t.Errorf("req_2 bytes not reset after compaction")
	}

	rSub := byReq["req_sub1"]
	if kvStr(rSub.Attributes, semconv.TermaAgentIDKey) != "sub42" || !kvBoolTrue(rSub.Attributes, semconv.TermaAgentIsSubagentKey) ||
		kvStr(rSub.Attributes, semconv.GenAIAgentNameKey) != "Explore" || kvStr(rSub.Attributes, semconv.TermaAgentTypeKey) != "Explore" ||
		kvStr(rSub.Attributes, semconv.TermaAgentParentIDKey) != "main" {
		t.Errorf("subagent api_request missing identity attrs")
	}

	var compRec *logspb.LogRecord
	skills := map[string]string{}
	for _, seg := range segs {
		if seg.SupplementalLogs == nil {
			continue
		}
		for _, lr := range seg.SupplementalLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
			switch lr.EventName {
			case semconv.TermaCompactionEvent:
				compRec = lr
			case semconv.TermaSkillLoadedEvent:
				skills[kvStr(lr.Attributes, semconv.TermaSkillNameKey)] = kvStr(lr.Attributes, semconv.TermaSkillSourceKey) + ":" + kvStr(lr.Attributes, semconv.TermaSkillTriggerKey)
			}
		}
	}
	if compRec == nil {
		t.Fatal("missing terma.compaction supplemental log")
	}
	if kvStr(compRec.Attributes, semconv.TermaCompactionTriggerKey) != semconv.TermaCompactionTriggerAuto ||
		kvInt(compRec.Attributes, semconv.TermaCompactionPreTokensKey) != 180000 ||
		kvInt(compRec.Attributes, semconv.TermaCompactionPostTokensKey) != 12000 ||
		kvInt(compRec.Attributes, semconv.TermaContextWindowSizeKey) != 1_000_000 ||
		kvStr(compRec.Attributes, semconv.TermaCompactionItemIDKey) == "" {
		t.Errorf("unexpected compaction attrs")
	}
	if skills["review-pr"] != semconv.TermaSkillSourcePrompt+":"+semconv.TermaSkillTriggerUser ||
		skills["deploy-check"] != semconv.TermaSkillSourceTool+":"+semconv.TermaSkillTriggerModel {
		t.Errorf("skills = %v, want review-pr=prompt:user and deploy-check=tool:model", skills)
	}
}

func TestClaudeLiveStatuslineObservationAndSkillHook(t *testing.T) {
	env := titleEnv(t)
	payload := `{"session_id":"` + titleSession + `","cwd":"` + env.Cwd + `","model":{"id":"claude-opus-4-6[1m]"},"context_window":{"context_window_size":1000000,"compaction_threshold":800000,"used_percentage":42.5,"current_usage":{"input_tokens":10000,"cache_creation_input_tokens":5000,"cache_read_input_tokens":410000}}}`
	env.Stdin = strings.NewReader(payload)
	if code := statusLine(context.Background(), env, statusLineOptions{CaptureOnly: true}); code != 0 {
		t.Fatalf("statusLine returned %d", code)
	}
	evs := hookruntest.Spooled(t, env.Spool)
	var obs *spool.Event
	for i := range evs {
		if evs[i].Name == semconv.TermaSessionObservationEvent {
			obs = &evs[i]
		}
	}
	if obs == nil {
		t.Fatalf("expected terma.session.observation, got %+v", evs)
	}
	if obs.Attrs[semconv.TermaContextWindowSizeKey] != float64(1_000_000) ||
		obs.Attrs[semconv.TermaCompactionThresholdKey] != float64(800_000) ||
		obs.Attrs[semconv.TermaContextTokensKey] != float64(425_000) ||
		obs.Attrs[semconv.TermaContextUsedPercentKey] != float64(42.5) {
		t.Fatalf("unexpected observation attrs: %+v", obs.Attrs)
	}

	txPath := filepath.Join(t.TempDir(), "subagent.jsonl")
	part1 := strings.Join([]string{
		`{"type":"assistant","uuid":"a1","sessionId":"` + titleSession + `","isSidechain":true,"timestamp":"2026-10-01T10:00:01Z","requestId":"req_sub_1","message":{"model":"claude-opus-4-6[1m]","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu-sk1","name":"Skill","input":{"skill":"release-prep"}},{"type":"tool_use","id":"tu-sk2","name":"Skill","input":{"skill":"broken-skill"}},{"type":"tool_use","id":"tu-rd1","name":"Read","input":{"file_path":"/work/a/main.go"}}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(txPath, []byte(part1), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	subID := contexttelemetry.AgentIdentity{AgentID: "sub-live-1", ParentAgentID: titleSession, AgentName: "explore", IsSubagent: true}
	captureClaudeCallResponsesForAgent(env, r, titleSession, txPath, subID)

	part2 := strings.Join([]string{
		`{"type":"user","uuid":"u1","sessionId":"` + titleSession + `","isSidechain":true,"timestamp":"2026-10-01T10:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"tu-sk1","content":"loaded"},{"type":"tool_result","tool_use_id":"tu-sk2","content":"denied","is_error":true},{"type":"tool_result","tool_use_id":"tu-rd1","content":"package main"}]}}`,
		`{"type":"assistant","uuid":"a2","sessionId":"` + titleSession + `","isSidechain":true,"timestamp":"2026-10-01T10:00:03Z","requestId":"req_sub_2","message":{"model":"claude-opus-4-6[1m]","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`,
	}, "\n") + "\n"
	f, err := os.OpenFile(txPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(part2); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	captureClaudeCallResponsesForAgent(env, r, titleSession, txPath, subID)

	evs = hookruntest.Spooled(t, env.Spool)
	var foundSkill, foundFailed, foundSubResp bool
	for _, ev := range evs {
		if ev.Name == semconv.TermaSkillLoadedEvent {
			if ev.Attrs[semconv.TermaSkillNameKey] == "release-prep" && ev.Attrs[semconv.TermaSkillSourceKey] == semconv.TermaSkillSourceTool {
				foundSkill = true
			}
			if ev.Attrs[semconv.TermaSkillNameKey] == "broken-skill" {
				foundFailed = true
			}
		}
		if ev.Name == semconv.TermaModelCallResponseEvent && ev.Attrs[semconv.TermaModelCallIDKey] == "req_sub_2" {
			foundSubResp = true
			if got, ok := ev.Attrs[semconv.TermaModelCallCategoryKey]; ok {
				t.Errorf("live subagent model_call.category = %v, want omitted", got)
			}
			if ev.Attrs[semconv.TermaContextWindowSizeKey] != float64(1_000_000) {
				t.Errorf("live subagent context window = %v, want 1000000", ev.Attrs[semconv.TermaContextWindowSizeKey])
			}
			filesBytes, _ := ev.Attrs[semconv.TermaContextBreakdownFilesBytesKey].(float64)
			if filesBytes <= 0 {
				t.Errorf("live subagent files_bytes = %v, want > 0 across incremental scan", ev.Attrs[semconv.TermaContextBreakdownFilesBytesKey])
			}
		}
	}
	if !foundSkill || foundFailed || !foundSubResp {
		t.Fatalf("live scan mismatch: foundSkill=%v foundFailed=%v foundSubResp=%v", foundSkill, foundFailed, foundSubResp)
	}
}

func TestClaudeLiveMetaCompactionAndModelSwitch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	txPath := filepath.Join(dir, "live.jsonl")
	lines := strings.Join([]string{
		`{"type":"api-request","id":"ref1","sessionId":"` + titleSession + `","timestamp":"2026-10-01T10:00:00Z","params":{"system":"` + strings.Repeat("s", 498) + `"}}`,
		`{"type":"user","uuid":"u1","sessionId":"` + titleSession + `","isMeta":true,"timestamp":"2026-10-01T10:00:01Z","message":{"role":"user","content":"injected meta prompt body"}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"` + titleSession + `","timestamp":"2026-10-01T10:00:02Z","requestId":"req_1","requestRef":"ref1","message":{"model":"claude-opus-4-6[1m]","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}}`,
		`{"type":"assistant","uuid":"a2","sessionId":"` + titleSession + `","timestamp":"2026-10-01T10:00:03Z","requestId":"req_2","message":{"model":"claude-sonnet-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"switched"}]}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb1","sessionId":"` + titleSession + `","timestamp":"2026-10-01T10:00:04Z","compactMetadata":{"trigger":"auto","preTokens":120000,"postTokens":20000}}`,
		`{"type":"user","uuid":"u2","sessionId":"` + titleSession + `","isCompactSummary":true,"timestamp":"2026-10-01T10:00:05Z","message":{"role":"user","content":"summary"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(txPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	var st callResponseState
	out, err := scanClaudeTranscript(txPath, "", &st, false)
	if err != nil {
		t.Fatalf("scanClaudeTranscript: %v", err)
	}
	if st.Bytes.SystemBytes != 500 {
		t.Fatalf("SystemBytes after meta+compact = %d, want 500", st.Bytes.SystemBytes)
	}
	if st.Bytes.MessagesBytes != 0 {
		t.Fatalf("MessagesBytes after compact = %d, want 0", st.Bytes.MessagesBytes)
	}
	if st.Bytes.SummaryBytes != int64(len("summary")) {
		t.Fatalf("SummaryBytes = %d, want %d", st.Bytes.SummaryBytes, len("summary"))
	}
	if len(out.Compactions) != 1 {
		t.Fatalf("compactions = %d, want 1", len(out.Compactions))
	}
	if out.Compactions[0].ContextWindow != 0 {
		t.Fatalf("compaction ContextWindow after switch to untagged model = %d, want 0", out.Compactions[0].ContextWindow)
	}
	if out.Compactions[0].Model != "claude-sonnet-4-6" {
		t.Fatalf("compaction Model = %q, want claude-sonnet-4-6", out.Compactions[0].Model)
	}
}

func TestClaudeForkSkipsCopiedMetaSkillsAndCompactions(t *testing.T) {
	t.Parallel()
	const (
		parentID = "11111111-1111-4111-8111-111111111111"
		forkID   = "22222222-2222-4222-8222-222222222222"
	)
	copied := []string{
		`{"type":"user","uuid":"u-c-meta","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:00Z","isMeta":true,"message":{"role":"user","content":"<command-name>copied-skill</command-name><skill-format>true</skill-format>"}}`,
		`{"type":"user","uuid":"u-c-1","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:01Z","message":{"role":"user","content":"copied prompt"}}`,
		`{"type":"assistant","uuid":"a-c-1","sessionId":"` + forkID + `","requestSessionId":"` + parentID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:02Z","requestId":"req_copied","message":{"id":"mc1","role":"assistant","model":"claude-opus-4-6[1m]","stop_reason":"end_turn","content":[{"type":"text","text":"copied reply"}],"usage":{"input_tokens":100,"output_tokens":20}}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-copied","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:03Z","compactMetadata":{"trigger":"auto","preTokens":150000,"postTokens":10000}}`,
	}
	native := []string{
		`{"type":"user","uuid":"u-n-meta","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:00Z","isMeta":true,"message":{"role":"user","content":"<command-name>native-skill</command-name><skill-format>true</skill-format>"}}`,
		`{"type":"user","uuid":"u-n-1","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:01Z","message":{"role":"user","content":"native prompt"}}`,
		`{"type":"assistant","uuid":"a-n-1","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:02Z","requestId":"req_native","message":{"id":"mn1","role":"assistant","model":"claude-opus-4-6[1m]","stop_reason":"end_turn","content":[{"type":"text","text":"native reply"}],"usage":{"input_tokens":200,"output_tokens":30}}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-native","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:03Z","compactMetadata":{"trigger":"manual","preTokens":90000,"postTokens":15000}}`,
	}

	dir := t.TempDir()
	onlyCopiedPath := filepath.Join(dir, "copied-only.jsonl")
	if err := os.WriteFile(onlyCopiedPath, []byte(strings.Join(copied, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var copiedOnlySegs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "claude", SessionID: forkID, Path: onlyCopiedPath,
	}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		copiedOnlySegs = append(copiedOnlySegs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(copiedOnlySegs) != 0 {
		t.Fatalf("copied-only fork emitted %d segments, want 0", len(copiedOnlySegs))
	}

	forkPath := filepath.Join(dir, "fork-with-native.jsonl")
	all := append(append([]string{}, copied...), native...)
	if err := os.WriteFile(forkPath, []byte(strings.Join(all, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "claude", SessionID: forkID, Path: forkPath,
	}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var skills, compactions []string
	for _, seg := range segs {
		if seg.SupplementalLogs == nil {
			continue
		}
		for _, lr := range seg.SupplementalLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
			switch lr.EventName {
			case semconv.TermaSkillLoadedEvent:
				skills = append(skills, kvStr(lr.Attributes, semconv.TermaSkillNameKey))
			case semconv.TermaCompactionEvent:
				compactions = append(compactions, kvStr(lr.Attributes, semconv.TermaCompactionItemIDKey))
			}
		}
	}
	if strings.Join(skills, ",") != "native-skill" {
		t.Errorf("fork skills = %v, want [native-skill]", skills)
	}
	if strings.Join(compactions, ",") != "cb-native" {
		t.Errorf("fork compactions = %v, want [cb-native]", compactions)
	}
}

func TestClaudeRealSlashCommandSkillHistoryAndLive(t *testing.T) {
	const sid = "33333333-3333-4333-8333-333333333333"
	lines := []string{
		`{"type":"user","uuid":"u1","sessionId":"` + sid + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:00Z","message":{"role":"user","content":"<command-message>my-skill</command-message>\n<command-name>/my-skill</command-name>\n<command-args>args</command-args>"}}`,
		`{"type":"user","uuid":"u2","sessionId":"` + sid + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:01Z","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /home/u/.claude/skills/my-skill\n\n# My Skill"}]}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"` + sid + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:02Z","requestId":"req_1","message":{"id":"m1","role":"assistant","model":"claude-opus-4-6[1m]","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu1","name":"Skill","input":{"skill":"tool-skill"}}],"usage":{"input_tokens":100,"output_tokens":20}}}`,
		`{"type":"user","uuid":"u3","sessionId":"` + sid + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"loaded"}]}}`,
		`{"type":"user","uuid":"u4","sessionId":"` + sid + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:04Z","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /home/u/.claude/skills/tool-skill\n\n# Tool Skill"}]}}`,
		`{"type":"user","uuid":"u5","sessionId":"` + sid + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:05Z","message":{"role":"user","content":"<command-message>compact</command-message>\n<command-name>/compact</command-name>"}}`,
		`{"type":"user","uuid":"u6","sessionId":"` + sid + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:06Z","message":{"role":"user","content":"<command-message>login</command-message>\n<command-name>/login</command-name>"}}`,
		`{"type":"assistant","uuid":"a2","sessionId":"` + sid + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:07Z","requestId":"req_2","message":{"id":"m2","role":"assistant","model":"claude-opus-4-6[1m]","stop_reason":"end_turn","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":120,"output_tokens":10}}}`,
	}
	txPath := filepath.Join(t.TempDir(), sid+".jsonl")
	if err := os.WriteFile(txPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var histSkills []string
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "claude", SessionID: sid, Path: txPath,
	}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		if seg.SupplementalLogs == nil {
			return nil
		}
		for _, lr := range seg.SupplementalLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
			if lr.EventName == semconv.TermaSkillLoadedEvent {
				histSkills = append(histSkills, kvStr(lr.Attributes, semconv.TermaSkillNameKey)+":"+kvStr(lr.Attributes, semconv.TermaSkillSourceKey))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(histSkills, ",") != "my-skill:prompt,tool-skill:tool" {
		t.Fatalf("history skills = %v, want [my-skill:prompt tool-skill:tool]", histSkills)
	}

	env := titleEnv(t)
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	captureClaudeCallResponses(env, r, sid, txPath)
	var liveSkills []string
	for _, ev := range hookruntest.Spooled(t, env.Spool) {
		if ev.Name == semconv.TermaSkillLoadedEvent {
			name, _ := ev.Attrs[semconv.TermaSkillNameKey].(string)
			src, _ := ev.Attrs[semconv.TermaSkillSourceKey].(string)
			liveSkills = append(liveSkills, name+":"+src)
		}
	}
	if strings.Join(liveSkills, ",") != "my-skill:prompt,tool-skill:tool" {
		t.Fatalf("live skills = %v, want [my-skill:prompt tool-skill:tool]", liveSkills)
	}
}

func TestClaudeLiveStopForkSkipsCopiedCompactionsAndSkills(t *testing.T) {
	const (
		parentID = "11111111-1111-4111-8111-111111111111"
		forkID   = "22222222-2222-4222-8222-222222222222"
	)
	copied := []string{
		`{"type":"user","uuid":"u-c-meta","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:00Z","isMeta":true,"message":{"role":"user","content":"<command-name>copied-skill</command-name><skill-format>true</skill-format>"}}`,
		`{"type":"user","uuid":"u-c-1","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:01Z","message":{"role":"user","content":"copied prompt"}}`,
		`{"type":"assistant","uuid":"a-c-1","sessionId":"` + forkID + `","requestSessionId":"` + parentID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:02Z","requestId":"req_copied","message":{"id":"mc1","role":"assistant","model":"claude-opus-4-6[1m]","stop_reason":"end_turn","content":[{"type":"text","text":"copied reply"}]}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-copied","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:03Z","compactMetadata":{"trigger":"auto","preTokens":150000,"postTokens":10000}}`,
	}
	native := []string{
		`{"type":"user","uuid":"u-n-cmd","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:00Z","message":{"role":"user","content":"<command-message>native-skill</command-message>\n<command-name>/native-skill</command-name>"}}`,
		`{"type":"user","uuid":"u-n-meta","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:01Z","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /home/u/.claude/skills/native-skill\n\n# Native"}]}}`,
		`{"type":"assistant","uuid":"a-n-1","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:02Z","requestId":"req_native","message":{"id":"mn1","role":"assistant","model":"claude-opus-4-6[1m]","stop_reason":"end_turn","content":[{"type":"text","text":"native reply"}]}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-native","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:03Z","compactMetadata":{"trigger":"manual","preTokens":90000,"postTokens":15000}}`,
	}

	dir := t.TempDir()
	forkPath := filepath.Join(dir, "fork.jsonl")
	all := append(append([]string{}, copied...), native...)
	if err := os.WriteFile(forkPath, []byte(strings.Join(all, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := titleEnv(t)
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	captureClaudeCallResponses(env, r, forkID, forkPath)

	var calls, skills, comps []string
	for _, ev := range hookruntest.Spooled(t, env.Spool) {
		switch ev.Name {
		case semconv.TermaModelCallResponseEvent:
			if id, _ := ev.Attrs[semconv.TermaModelCallIDKey].(string); id != "" {
				calls = append(calls, id)
			}
		case semconv.TermaSkillLoadedEvent:
			if sk, _ := ev.Attrs[semconv.TermaSkillNameKey].(string); sk != "" {
				skills = append(skills, sk)
			}
		case semconv.TermaCompactionEvent:
			if id, _ := ev.Attrs[semconv.TermaCompactionItemIDKey].(string); id != "" {
				comps = append(comps, id)
			}
		}
	}
	if strings.Join(calls, ",") != "req_native" {
		t.Errorf("live fork calls = %v, want [req_native]", calls)
	}
	if strings.Join(skills, ",") != "native-skill" {
		t.Errorf("live fork skills = %v, want [native-skill]", skills)
	}
	if strings.Join(comps, ",") != "cb-native" {
		t.Errorf("live fork compactions = %v, want [cb-native]", comps)
	}
}

func TestClaudeUnmarkedForkDropsCopiedPromptSkillsHistoryAndLive(t *testing.T) {
	const (
		parentID = "44444444-4444-4444-8444-444444444444"
		forkID   = "55555555-5555-4555-8555-555555555555"
	)
	prefix := []string{
		`{"type":"assistant","uuid":"a-c-0","sessionId":"` + forkID + `","requestSessionId":"` + parentID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:00Z","requestId":"req_copied_0","message":{"id":"mc0","role":"assistant","model":"claude-opus-4-6[1m]","stop_reason":"end_turn","content":[{"type":"text","text":"earlier copied reply"}],"usage":{"input_tokens":50,"output_tokens":10}}}`,
		`{"type":"user","uuid":"u-c-1","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:01Z","message":{"role":"user","content":"<command-message>copied-one</command-message>\n<command-name>/copied-one</command-name>"}}`,
		`{"type":"user","uuid":"u-c-1-meta","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:00:02Z","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /home/u/.claude/skills/copied-one\n\n# Copied"}]}}`,
		`{"type":"user","uuid":"u-n-2","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:00Z","message":{"role":"user","content":"<command-message>native-two</command-message>\n<command-name>/native-two</command-name>"}}`,
		`{"type":"user","uuid":"u-n-2-meta","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:01Z","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /home/u/.claude/skills/native-two\n\n# Native"}]}}`,
	}
	nativeReply := `{"type":"assistant","uuid":"a-n-2","sessionId":"` + forkID + `","cwd":"/work/a","timestamp":"2026-10-01T10:01:02Z","requestId":"req_native_2","message":{"id":"mn2","role":"assistant","model":"claude-opus-4-6[1m]","stop_reason":"end_turn","content":[{"type":"text","text":"native reply"}],"usage":{"input_tokens":120,"output_tokens":20}}}`

	fullPath := filepath.Join(t.TempDir(), forkID+".jsonl")
	full := append(append([]string{}, prefix...), nativeReply)
	if err := os.WriteFile(fullPath, []byte(strings.Join(full, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var histSkills []string
	err := Agent{}.ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "claude",
		SessionID:    forkID,
		Path:         fullPath,
	}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		if seg.SupplementalLogs == nil {
			return nil
		}
		for _, rl := range seg.SupplementalLogs.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					if lr.EventName == semconv.TermaSkillLoadedEvent {
						histSkills = append(histSkills, kvStr(lr.Attributes, semconv.TermaSkillNameKey))
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ReadHistory: %v", err)
	}
	if strings.Join(histSkills, ",") != "native-two" {
		t.Fatalf("history unmarked-fork 2-prompt skills = %v, want [native-two]", histSkills)
	}

	incPath := filepath.Join(t.TempDir(), "inc-fork.jsonl")
	if err := os.WriteFile(incPath, []byte(strings.Join(prefix, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var st callResponseState
	scan1, err := scanClaudeTranscript(incPath, forkID, &st, false)
	if err != nil {
		t.Fatalf("scan1: %v", err)
	}
	if len(scan1.Skills) != 0 {
		t.Fatalf("scan1 before native reply leaked skills: %+v", scan1.Skills)
	}
	if err := os.WriteFile(incPath, []byte(strings.Join(full, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scan2, err := scanClaudeTranscript(incPath, forkID, &st, false)
	if err != nil {
		t.Fatalf("scan2: %v", err)
	}
	var liveSkills []string
	for _, sk := range scan2.Skills {
		liveSkills = append(liveSkills, sk.Name)
	}
	if strings.Join(liveSkills, ",") != "native-two" {
		t.Fatalf("live incremental unmarked-fork skills = %v, want [native-two]", liveSkills)
	}
}
