package omp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func ompKVMap(kvs []*commonpb.KeyValue) map[string]*commonpb.AnyValue {
	out := make(map[string]*commonpb.AnyValue, len(kvs))
	for _, kv := range kvs {
		out[kv.Key] = kv.Value
	}
	return out
}

func TestOmpContextTelemetryHistory(t *testing.T) {
	agentDir := ompOnlyAgentDir(t)
	proj := filepath.Join(agentDir, "sessions", "--repo--")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(proj, "2026-11-20T10-00-00-000Z_omp-main-1.jsonl")
	subDir := filepath.Join(proj, "2026-11-20T10-00-00-000Z_omp-main-1")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	subPath := filepath.Join(subDir, "0-scout.jsonl")

	mainLines := strings.Join([]string{
		`{"type":"session","version":3,"id":"omp-main-1","timestamp":"2026-11-20T10:00:00Z","cwd":"/repo"}`,
		`{"type":"session_init","timestamp":"2026-11-20T10:00:01Z","systemPrompt":"You are OMP assistant.","tools":["read","bash"],"contextWindow":200000,"compactionThreshold":170000}`,
		`{"type":"model_change","timestamp":"2026-11-20T10:00:02Z","role":"default","model":"anthropic/claude-sonnet-4"}`,
		`{"type":"message","id":"u1","timestamp":"2026-11-20T10:00:03Z","message":{"role":"user","content":"<skill><name>prompt-skill</name></skill>\nInspect deploy skill","timestamp":1795082403000}}`,
		`{"type":"message","id":"a1","timestamp":"2026-11-20T10:00:05Z","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-4","stopReason":"toolUse","usage":{"input":1000,"output":80,"cacheRead":0,"cacheWrite":0,"totalTokens":1080},"timestamp":1795082405000,"content":[{"type":"text","text":"Reading skill file."},{"type":"toolCall","id":"tc-1","name":"read","arguments":{"path":"skill://deploy/SKILL.md"}}]}}`,
		`{"type":"message","id":"tr1","timestamp":"2026-11-20T10:00:06Z","message":{"role":"toolResult","toolCallId":"tc-1","toolName":"read","isError":false,"timestamp":1795082406000,"content":[{"type":"text","text":"deploy skill body content"}]}}`,
		`{"type":"model_usage","id":"mu1","timestamp":"2026-11-20T10:00:07Z","purpose":"compaction","provider":"anthropic","model":"claude-haiku-4","stopReason":"stop","usage":{"input":5000,"output":200}}`,
		`{"type":"compaction","id":"cmp1","timestamp":"2026-11-20T10:00:08Z","trigger":"auto","tokensBefore":172000,"tokensAfter":18000,"summary":"Short summary after compaction.","duration":450}`,
		`{"type":"message","id":"u2","timestamp":"2026-11-20T10:00:09Z","message":{"role":"user","content":"Continue work","timestamp":1795082409000}}`,
		`{"type":"message","id":"a2","timestamp":"2026-11-20T10:00:10Z","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-4","stopReason":"stop","usage":{"input":18500,"output":50,"cacheRead":0,"cacheWrite":0,"totalTokens":18550},"timestamp":1795082410000,"content":[{"type":"text","text":"Continuing cleanly."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(mainPath, []byte(mainLines), 0o600); err != nil {
		t.Fatal(err)
	}

	subLines := strings.Join([]string{
		`{"type":"session","version":3,"id":"omp-sub-1","timestamp":"2026-11-20T10:00:04Z","cwd":"/repo","parentSession":` + mustJSON(mainPath) + `}`,
		`{"type":"session_init","timestamp":"2026-11-20T10:00:04Z","agent":"scout","systemPrompt":"Subagent instructions."}`,
		`{"type":"message","id":"su1","timestamp":"2026-11-20T10:00:04Z","message":{"role":"user","content":"Check tests","timestamp":1795082404000}}`,
		`{"type":"message","id":"sa1","timestamp":"2026-11-20T10:00:05Z","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4","stopReason":"stop","usage":{"input":300,"output":40},"timestamp":1795082405000,"content":[{"type":"text","text":"Tests look green."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(subPath, []byte(subLines), 0o600); err != nil {
		t.Fatal(err)
	}

	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
	if err != nil || len(files) != 1 {
		t.Fatalf("DiscoverHistory = %+v (%v), want 1", files, err)
	}

	var spans []*tracepb.Span
	var logs []*logspb.LogRecord
	err = Agent{}.ReadHistory(context.Background(), files[0], agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		for _, rs := range seg.NativeTraces.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				spans = append(spans, ss.GetSpans()...)
			}
		}
		for _, rl := range seg.SupplementalLogs.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				logs = append(logs, sl.GetLogRecords()...)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ReadHistory: %v", err)
	}

	var mainBefore, mainAfter, subChat, auxSpan, toolSpan *tracepb.Span
	for _, sp := range spans {
		attrs := ompKVMap(sp.Attributes)
		op := attrs["gen_ai.operation.name"].GetStringValue()
		switch {
		case attrs[semconv.TermaModelCallCategoryKey].GetStringValue() == "auxiliary":
			auxSpan = sp
		case op == "chat" && attrs[semconv.TermaAgentIsSubagentKey].GetBoolValue():
			subChat = sp
		case op == "chat":
			if mainBefore == nil {
				mainBefore = sp
			} else {
				mainAfter = sp
			}
		case op == "execute_tool":
			toolSpan = sp
		}
	}

	if mainBefore == nil || mainAfter == nil {
		t.Fatalf("expected two main chat spans, got before=%v after=%v", mainBefore != nil, mainAfter != nil)
	}
	bAttrs := ompKVMap(mainBefore.Attributes)
	if got := bAttrs[semconv.TermaContextWindowSizeKey].GetIntValue(); got != 200000 {
		t.Fatalf("mainBefore context_window = %d, want 200000", got)
	}
	if got := bAttrs[semconv.TermaCompactionThresholdKey].GetIntValue(); got != 170000 {
		t.Fatalf("mainBefore compaction_threshold = %d, want 170000", got)
	}
	if _, ok := bAttrs[semconv.TermaModelCallCategoryKey]; ok {
		t.Fatalf("mainBefore model_call.category = %q, want omitted", bAttrs[semconv.TermaModelCallCategoryKey].GetStringValue())
	}
	if got := bAttrs[semconv.TermaContextBreakdownSystemBytesKey].GetIntValue(); got != int64(len("You are OMP assistant.")) {
		t.Fatalf("mainBefore system_bytes = %d, want %d", got, len("You are OMP assistant."))
	}
	if got := bAttrs[semconv.TermaContextBreakdownMessagesBytesKey].GetIntValue(); got <= 0 {
		t.Fatalf("mainBefore messages_bytes = %d, want > 0", got)
	}

	aAttrs := ompKVMap(mainAfter.Attributes)
	if got := aAttrs[semconv.TermaContextBreakdownSummaryBytesKey].GetIntValue(); got != int64(len("Short summary after compaction.")) {
		t.Fatalf("mainAfter summary_bytes = %d, want %d", got, len("Short summary after compaction."))
	}
	if got := aAttrs[semconv.TermaContextBreakdownFilesBytesKey].GetIntValue(); got != 0 {
		t.Fatalf("mainAfter files_bytes = %d, want 0 after compaction reset", got)
	}

	if subChat == nil {
		t.Fatalf("expected subagent chat span")
	}
	sAttrs := ompKVMap(subChat.Attributes)
	if got := sAttrs[semconv.TermaAgentIDKey].GetStringValue(); got != "0-scout" {
		t.Fatalf("subChat agent.id = %q, want 0-scout", got)
	}
	if got := sAttrs["gen_ai.conversation.id"].GetStringValue(); got != "omp-sub-1" {
		t.Fatalf("subChat conversation.id = %q, want omp-sub-1", got)
	}
	if got := sAttrs[semconv.TermaAgentParentIDKey].GetStringValue(); got != "omp-main-1" {
		t.Fatalf("subChat agent.parent.id = %q, want omp-main-1", got)
	}
	if got := sAttrs[semconv.GenAIAgentNameKey].GetStringValue(); got != "scout" {
		t.Fatalf("subChat agent.name = %q, want scout", got)
	}
	if got := sAttrs[semconv.TermaAgentTypeKey].GetStringValue(); got != "scout" {
		t.Fatalf("subChat agent.type = %q, want scout", got)
	}

	if auxSpan == nil {
		t.Fatalf("expected auxiliary model_usage span")
	}
	auxAttrs := ompKVMap(auxSpan.Attributes)
	if _, ok := auxAttrs[semconv.TermaContextBreakdownMessagesBytesKey]; ok {
		t.Fatalf("auxiliary span must not carry main agent byte counters")
	}

	if toolSpan == nil {
		t.Fatalf("expected execute_tool span")
	}
	if got := ompKVMap(toolSpan.Attributes)[semconv.TermaSkillNameKey].GetStringValue(); got != "deploy" {
		t.Fatalf("toolSpan skill.name = %q, want deploy", got)
	}

	var compLog *logspb.LogRecord
	skills := map[string]string{}
	for _, lr := range logs {
		attrs := ompKVMap(lr.Attributes)
		switch lr.EventName {
		case semconv.TermaCompactionEvent:
			compLog = lr
		case semconv.TermaSkillLoadedEvent:
			skills[attrs[semconv.TermaSkillNameKey].GetStringValue()] = attrs[semconv.TermaSkillSourceKey].GetStringValue()
		}
	}
	if compLog == nil {
		t.Fatalf("expected terma.compaction log record")
	}
	cAttrs := ompKVMap(compLog.Attributes)
	if got := cAttrs[semconv.TermaCompactionPreTokensKey].GetIntValue(); got != 172000 {
		t.Fatalf("compaction pre_tokens = %d, want 172000", got)
	}
	if got := cAttrs[semconv.TermaCompactionPostTokensKey].GetIntValue(); got != 18000 {
		t.Fatalf("compaction post_tokens = %d, want 18000", got)
	}
	if got := cAttrs[semconv.TermaCompactionTriggerKey].GetStringValue(); got != semconv.TermaCompactionTriggerAuto {
		t.Fatalf("compaction trigger = %q, want auto", got)
	}
	if skills["prompt-skill"] != semconv.TermaSkillSourcePrompt || skills["deploy"] != semconv.TermaSkillSourceTool {
		t.Fatalf("skills = %v, want prompt-skill=prompt and deploy=tool", skills)
	}
}

func TestOmpContextWindowAbsentWhenUnknown(t *testing.T) {
	agentDir := ompOnlyAgentDir(t)
	proj := filepath.Join(agentDir, "sessions", "--repo--")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(proj, "2026-11-20T10-00-00-000Z_omp-min-1.jsonl")
	lines := strings.Join([]string{
		`{"type":"session","version":3,"id":"omp-min-1","timestamp":"2026-11-20T10:00:00Z","cwd":"/repo"}`,
		`{"type":"message","id":"u1","timestamp":"2026-11-20T10:00:01Z","message":{"role":"user","content":"hi","timestamp":1795082401000}}`,
		`{"type":"message","id":"a1","timestamp":"2026-11-20T10:00:02Z","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-4","stopReason":"stop","usage":{"input":10,"output":5},"timestamp":1795082402000,"content":[{"type":"text","text":"hello"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
	if err != nil || len(files) != 1 {
		t.Fatalf("DiscoverHistory = %+v (%v)", files, err)
	}
	err = Agent{}.ReadHistory(context.Background(), files[0], agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		for _, rs := range seg.NativeTraces.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				for _, sp := range ss.GetSpans() {
					attrs := ompKVMap(sp.Attributes)
					if _, ok := attrs[semconv.TermaContextWindowSizeKey]; ok {
						t.Fatalf("unexpected context_window when unknown")
					}
					if _, ok := attrs[semconv.TermaCompactionThresholdKey]; ok {
						t.Fatalf("unexpected compaction_threshold when unknown")
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOmpLiveContextHooks(t *testing.T) {
	t.Parallel()
	root, stateDir, sp := hookruntest.Project(t)
	ctx := context.Background()
	run := func(fn func(context.Context, hookrun.Env) error, body string) {
		t.Helper()
		env := hookrun.Env{
			StateDir: stateDir,
			Now:      time.Now(),
			Cwd:      root,
			Policy:   hookruntest.Admitting(root),
			Stdin:    strings.NewReader(body),
			Spool:    sp,
			Version:  "test",
		}
		if err := fn(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	run(contextObservation, `{"session_id":"omp-live-1","parent_session_id":"omp-parent-1","cwd":"`+hookruntest.InJSON(root)+`","model":"claude-sonnet-4","context_window":200000,"compaction_threshold":160000}`)
	run(compaction, `{"session_id":"omp-live-1","cwd":"`+hookruntest.InJSON(root)+`","model":"claude-sonnet-4","trigger":"manual","pre_tokens":150000,"post_tokens":20000,"context_window":200000}`)
	run(skillLoaded, `{"session_id":"omp-live-1","parent_session_id":"omp-parent-1","cwd":"`+hookruntest.InJSON(root)+`","skill_name":"deploy","skill_source":"tool","tool_name":"read","tool_call_id":"tc-1"}`)
	run(skillLoaded, `{"session_id":"omp-live-1","cwd":"`+hookruntest.InJSON(root)+`","skills":["alpha","beta","alpha"],"skill_source":"prompt"}`)

	spooled := hookruntest.Spooled(t, sp)
	obs := hookruntest.Named(spooled, semconv.TermaSessionObservationEvent)
	if len(obs) != 1 || obs[0].Attrs[semconv.TermaContextWindowSizeKey] != float64(200000) || obs[0].Attrs[semconv.TermaCompactionThresholdKey] != float64(160000) {
		t.Fatalf("observations = %+v, want context_window_size=200000 compaction_threshold=160000", obs)
	}
	if obs[0].SessionID != "omp-live-1" {
		t.Fatalf("observation session.id = %q, want omp-live-1", obs[0].SessionID)
	}
	for _, req := range []string{
		semconv.GenAIMainAgentNameKey,
		semconv.TermaEvidenceSourceKey,
		semconv.TermaHookEventKey,
		semconv.TermaObservationIDKey,
		semconv.TermaObservationSequenceKey,
		semconv.TermaObservationStreamKey,
	} {
		if _, ok := obs[0].Attrs[req]; !ok {
			t.Fatalf("observation missing required attr %s: %+v", req, obs[0].Attrs)
		}
	}
	for _, forbidden := range []string{semconv.TermaSessionParentIDKey, semconv.TermaAgentIDKey, semconv.TermaAgentParentIDKey, semconv.TermaAgentIsSubagentKey} {
		if _, ok := obs[0].Attrs[forbidden]; ok {
			t.Fatalf("observation emitted undeclared attr %s: %+v", forbidden, obs[0].Attrs)
		}
	}
	comps := hookruntest.Named(spooled, semconv.TermaCompactionEvent)
	if len(comps) != 1 || comps[0].Attrs[semconv.TermaCompactionPreTokensKey] != float64(150000) || comps[0].Attrs[semconv.TermaCompactionTriggerKey] != semconv.TermaCompactionTriggerManual || comps[0].Attrs[semconv.TermaCompactionItemIDKey] == "" {
		t.Fatalf("compactions = %+v", comps)
	}
	skills := hookruntest.Named(spooled, semconv.TermaSkillLoadedEvent)
	if len(skills) != 3 {
		t.Fatalf("skills count = %d, want 3 (deploy + deduped alpha/beta): %+v", len(skills), skills)
	}
	if skills[0].Attrs[semconv.TermaSkillNameKey] != "deploy" || skills[0].Attrs[semconv.TermaAgentIsSubagentKey] != true {
		t.Fatalf("skills[0] = %+v", skills[0])
	}
	if _, ok := skills[0].Attrs[semconv.TermaSessionParentIDKey]; ok {
		t.Fatalf("skill event emitted undeclared %s", semconv.TermaSessionParentIDKey)
	}
	if skills[1].Attrs[semconv.TermaSkillNameKey] != "alpha" || skills[2].Attrs[semconv.TermaSkillNameKey] != "beta" {
		t.Fatalf("batched skills = %+v, want alpha then beta", skills[1:])
	}
}

func TestOmpContractVectorsViaNode(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	vectorsPath, err := filepath.Abs(filepath.Join("..", "internal", "contexttelemetry", "testdata", "contract_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	rawExt, err := os.ReadFile("terma-omp.ts")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	extPath := filepath.Join(dir, "terma-omp.ts")
	src := string(rawExt) + "\nexport const __test = { skillFromPath, extractPromptSkills, extractToolSkill }\n"
	if err := os.WriteFile(extPath, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := filepath.Join(dir, "check.mjs")
	script := `
import fs from "node:fs"
import assert from "node:assert/strict"
import { pathToFileURL } from "node:url"
const { __test } = await import(pathToFileURL(process.argv[2]).href)
const vec = JSON.parse(fs.readFileSync(process.argv[3], "utf8"))
for (const tc of vec.skill_paths) {
  assert.equal(__test.skillFromPath(tc.path), tc.want, "path: " + tc.path)
}
for (const tc of vec.prompt_skills) {
  assert.deepEqual(__test.extractPromptSkills(tc.text), tc.want, "prompt: " + tc.text)
}
for (const tc of vec.tool_skills) {
  assert.equal(__test.extractToolSkill(tc.tool, tc.input), tc.want, "tool: " + tc.tool)
}
`
	if err := os.WriteFile(runner, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, runner, extPath, vectorsPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("omp contract vectors failed: %v\n%s", err, out)
	}
}

func TestOmpCustomMessageSkillPrivacyGating(t *testing.T) {
	agentDir := ompOnlyAgentDir(t)
	proj := filepath.Join(agentDir, "sessions", "--repo--")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(proj, "2026-11-20T10-00-00-000Z_omp-cm-1.jsonl")
	lines := strings.Join([]string{
		`{"type":"session","version":3,"id":"omp-cm-1","timestamp":"2026-11-20T10:00:00Z","cwd":"/repo"}`,
		`{"type":"custom_message","id":"cm1","timestamp":"2026-11-20T10:00:01Z","customType":"skills/audit/SKILL.md","content":"<skill><name>review</name></skill>"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
	if err != nil || len(files) != 1 {
		t.Fatalf("DiscoverHistory = %+v (%v)", files, err)
	}
	found := map[string]bool{}
	err = Agent{}.ReadHistory(context.Background(), files[0], agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		if seg.SupplementalLogs == nil {
			return nil
		}
		for _, rl := range seg.SupplementalLogs.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					if lr.EventName != semconv.TermaSkillLoadedEvent {
						continue
					}
					attrs := ompKVMap(lr.Attributes)
					name := attrs[semconv.TermaSkillNameKey].GetStringValue()
					if srcKV, ok := attrs[semconv.TermaSkillSourceKey]; ok {
						t.Errorf("OMP custom_message skill %q has %s=%q, want omitted", name, semconv.TermaSkillSourceKey, srcKV.GetStringValue())
					}
					src := attrs[semconv.TermaSkillSourceKey].GetStringValue()
					if !delivery.StripSkillName(src, true, false) {
						t.Errorf("OMP custom_message skill %q must be stripped when prompts=true, toolContent=false", name)
					}
					if !delivery.StripSkillName(src, false, true) {
						t.Errorf("OMP custom_message skill %q must be stripped when prompts=false, toolContent=true", name)
					}
					if delivery.StripSkillName(src, true, true) {
						t.Errorf("OMP custom_message skill %q must be preserved when prompts=true, toolContent=true", name)
					}
					found[name] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found["audit"] || !found["review"] {
		t.Fatalf("missing expected OMP custom_message skills: %v", found)
	}
}
