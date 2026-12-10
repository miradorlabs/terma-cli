package muse

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func allLogRecords(logs *logspb.LogsData) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, rl := range logs.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			out = append(out, sl.GetLogRecords()...)
		}
	}
	return out
}

func recordAttrs(lr *logspb.LogRecord) map[string]any {
	out := map[string]any{}
	for _, kv := range lr.GetAttributes() {
		out[kv.Key] = plain(kv.GetValue())
	}
	return out
}

func TestMuseFixtureContextTelemetry(t *testing.T) {
	_, logs := historyLogs(t, fixturePath(), agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: admitAll})
	records := allLogRecords(logs)

	var (
		skillLoaded   []map[string]any
		compactions   []map[string]any
		rootCompleted []map[string]any
		rootAllModels []map[string]any
		childModels   []map[string]any
		auxModels     []map[string]any
		skillTools    []map[string]any
	)
	for _, lr := range records {
		attrs := recordAttrs(lr)
		switch lr.GetEventName() {
		case semconv.TermaSkillLoadedEvent:
			skillLoaded = append(skillLoaded, attrs)
		case semconv.TermaCompactionEvent:
			compactions = append(compactions, attrs)
		case semconv.TermaModelCallEvent:
			if attrs[semconv.TermaModelCallCategoryKey] == semconv.TermaModelCallCategoryAuxiliary {
				auxModels = append(auxModels, attrs)
			} else if attrs[semconv.SessionIDKey] == fixtureChild {
				childModels = append(childModels, attrs)
			} else {
				rootAllModels = append(rootAllModels, attrs)
				if attrs[semconv.TermaOperationStatusKey] == "completed" {
					rootCompleted = append(rootCompleted, attrs)
				}
			}
		case semconv.TermaToolCallEvent:
			if attrs[semconv.GenAIToolNameKey] == "read_skill" {
				skillTools = append(skillTools, attrs)
			}
		}
	}

	if len(skillLoaded) != 1 {
		t.Fatalf("expected 1 skill_loaded event for completed read_skill, got %d: %+v", len(skillLoaded), skillLoaded)
	}
	if skillLoaded[0][semconv.TermaSkillNameKey] != "demo-skill" || skillLoaded[0][semconv.TermaSkillSourceKey] != semconv.TermaSkillSourceTool || skillLoaded[0][semconv.TermaSkillTriggerKey] != semconv.TermaSkillTriggerModel {
		t.Fatalf("unexpected skill_loaded attrs: %+v", skillLoaded[0])
	}
	if len(skillTools) != 2 {
		t.Fatalf("expected 2 read_skill tool calls, got %d", len(skillTools))
	}
	var completedSkillTools, erroredSkillTools int
	for _, st := range skillTools {
		if st[semconv.TermaOperationStatusKey] == "completed" {
			completedSkillTools++
			if st[semconv.TermaSkillSourceKey] != semconv.TermaSkillSourceTool || st[semconv.TermaSkillNameKey] != "demo-skill" {
				t.Fatalf("completed read_skill missing skill metadata: %+v", st)
			}
		} else {
			erroredSkillTools++
			if _, ok := st[semconv.TermaSkillNameKey]; ok {
				t.Fatalf("errored read_skill must not carry terma.skill.name: %+v", st)
			}
		}
	}
	if completedSkillTools != 1 || erroredSkillTools != 1 {
		t.Fatalf("expected 1 completed and 1 errored read_skill, got %d / %d", completedSkillTools, erroredSkillTools)
	}

	if len(compactions) != 1 {
		t.Fatalf("expected 1 compaction event from usage_family=compaction, got %d", len(compactions))
	}
	if compactions[0][semconv.GenAIConversationCompactedKey] != true {
		t.Fatalf("expected gen_ai.conversation.compacted=true, got %+v", compactions[0])
	}
	if _, ok := compactions[0][semconv.TermaContextWindowSizeKey]; ok {
		t.Fatalf("unknown context_window must be omitted on compaction: %+v", compactions[0])
	}

	if len(auxModels) != 2 {
		t.Fatalf("expected 2 auxiliary model calls, got %d", len(auxModels))
	}
	for _, aux := range auxModels {
		if aux[semconv.TermaModelCallCategoryKey] != semconv.TermaModelCallCategoryAuxiliary {
			t.Fatalf("auxiliary call missing terma.model_call.category: %+v", aux)
		}
		for _, k := range []string{
			semconv.TermaContextBreakdownMessagesBytesKey,
			semconv.TermaContextBreakdownToolsBytesKey,
			semconv.TermaContextBreakdownFilesBytesKey,
			semconv.TermaContextBreakdownSystemBytesKey,
			semconv.TermaContextBreakdownSummaryBytesKey,
		} {
			if _, ok := aux[k]; ok {
				t.Fatalf("auxiliary model call must not carry main byte counter %s: %+v", k, aux)
			}
		}
	}

	if len(rootAllModels) != 4 || len(rootCompleted) != 2 {
		t.Fatalf("expected 4 root model calls (2 completed), got %d (%d completed)", len(rootAllModels), len(rootCompleted))
	}
	for _, rm := range rootAllModels {
		if got, ok := rm[semconv.TermaModelCallCategoryKey]; ok {
			t.Fatalf("root model call category = %v, want omitted", got)
		}
		if _, ok := rm[semconv.TermaContextWindowSizeKey]; ok {
			t.Fatalf("unknown context_window must be omitted: %+v", rm)
		}
		if _, ok := rm[semconv.TermaCompactionThresholdKey]; ok {
			t.Fatalf("unknown compaction_threshold must be omitted: %+v", rm)
		}
		if rm[semconv.TermaAgentIsSubagentKey] == true {
			t.Fatalf("root model call marked as subagent: %+v", rm)
		}
	}
	if rootCompleted[0][semconv.TermaContextBreakdownMessagesBytesKey].(int64) <= 0 {
		t.Fatalf("expected positive root messages_bytes on first call: %+v", rootCompleted[0])
	}
	if rootCompleted[1][semconv.TermaContextBreakdownFilesBytesKey].(int64) <= 0 || rootCompleted[1][semconv.TermaContextBreakdownToolsBytesKey].(int64) <= 0 {
		t.Fatalf("expected positive root files_bytes and tools_bytes on second call: %+v", rootCompleted[1])
	}

	if len(childModels) != 1 {
		t.Fatalf("expected 1 child model call, got %d", len(childModels))
	}
	cm := childModels[0]
	if cm[semconv.TermaAgentIDKey] != fixtureChild ||
		cm[semconv.TermaAgentParentIDKey] != fixtureRoot ||
		cm[semconv.TermaAgentIsSubagentKey] != true ||
		cm[semconv.GenAIAgentNameKey] != "workflow-subagent" ||
		cm[semconv.TermaAgentTypeKey] != "workflow-subagent" {
		t.Fatalf("child model call missing subagent attribution: %+v", cm)
	}
	if cm[semconv.TermaContextBreakdownMessagesBytesKey].(int64) >= rootCompleted[0][semconv.TermaContextBreakdownMessagesBytesKey].(int64) {
		t.Fatalf("child byte counter should be isolated from root: child=%+v root=%+v", cm, rootCompleted[0])
	}
}

func TestMuseContextTelemetrySyntheticLimitsCompactionAndSkills(t *testing.T) {
	dir := t.TempDir()
	sid := fixtureRoot
	sessDir := filepath.Join(dir, sid)
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(sessDir, sessionFile)
	promptText := "<skill><name>deploy-check</name></skill>\nPlease run now."
	lines := `{"schema_version":1,"id":"ev-1","stream":{"id":"` + sid + `"},"sequence":1,"recorded_at":1796328388825435,"payload_type":"runtime.session.metadata","payload_schema_version":1,"payload":{"kind":"metadata","record":{"workspace_root":"/work/widgets","model_id":"muse-spark-1.3","provider_id":"meta","build":{"semver":"1.4.25"},"context_window":262144,"compaction_threshold":200000,"system_prompt":"You are Muse."}}}
{"schema_version":1,"id":"ev-2","stream":{"id":"` + sid + `"},"sequence":2,"recorded_at":1796328389255170,"payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","run_id":"run-1","event":{"kind":"started","prompt":"<skill><name>deploy-check</name></skill>\nPlease run now."}}}
{"schema_version":1,"id":"call-1","stream":{"id":"` + sid + `"},"sequence":3,"recorded_at":1796328390000000,"payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","run_id":"run-1","event":{"kind":"model_completed","duration_ms":500,"usage":{"input_tokens":12000,"output_tokens":120}}}}
{"schema_version":1,"id":"ev-4","stream":{"id":"` + sid + `"},"sequence":4,"recorded_at":1796328391000000,"payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","run_id":"run-1","event":{"kind":"context_compacted","message_id":"cmp-1","pre_tokens":185000,"post_tokens":42000,"trigger":"auto","summary":"Compacted history summary."}}}
{"schema_version":1,"id":"call-2","stream":{"id":"` + sid + `"},"sequence":5,"recorded_at":1796328392000000,"payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","run_id":"run-1","event":{"kind":"model_completed","duration_ms":400,"usage":{"input_tokens":42100,"output_tokens":80}}}}
`
	if err := os.WriteFile(logPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	_, logs := historyLogs(t, logPath, agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: admitAll})
	var (
		skills      []map[string]any
		compactions []map[string]any
		modelCalls  []map[string]any
	)
	for _, lr := range allLogRecords(logs) {
		attrs := recordAttrs(lr)
		switch lr.GetEventName() {
		case semconv.TermaSkillLoadedEvent:
			skills = append(skills, attrs)
		case semconv.TermaCompactionEvent:
			compactions = append(compactions, attrs)
		case semconv.TermaModelCallEvent:
			modelCalls = append(modelCalls, attrs)
		}
	}

	if len(skills) != 1 || skills[0][semconv.TermaSkillNameKey] != "deploy-check" || skills[0][semconv.TermaSkillSourceKey] != semconv.TermaSkillSourcePrompt {
		t.Fatalf("expected prompt skill deploy-check, got %+v", skills)
	}
	if len(compactions) != 1 {
		t.Fatalf("expected 1 compaction event, got %d", len(compactions))
	}
	cmp := compactions[0]
	if cmp[semconv.TermaCompactionPreTokensKey] != int64(185000) ||
		cmp[semconv.TermaCompactionPostTokensKey] != int64(42000) ||
		cmp[semconv.TermaCompactionTriggerKey] != semconv.TermaCompactionTriggerAuto ||
		cmp[semconv.TermaContextWindowSizeKey] != int64(262144) ||
		cmp[semconv.TermaCompactionThresholdKey] != int64(200000) {
		t.Fatalf("unexpected compaction attrs: %+v", cmp)
	}
	if len(modelCalls) != 2 {
		t.Fatalf("expected 2 model calls, got %d", len(modelCalls))
	}
	first, second := modelCalls[0], modelCalls[1]
	if first[semconv.TermaContextWindowSizeKey] != int64(262144) ||
		first[semconv.TermaCompactionThresholdKey] != int64(200000) ||
		first[semconv.TermaContextBreakdownSystemBytesKey] != int64(len("You are Muse.")) ||
		first[semconv.TermaContextBreakdownMessagesBytesKey] != int64(len(promptText)) {
		t.Fatalf("unexpected first model call context attrs: %+v", first)
	}
	if second[semconv.TermaContextBreakdownSystemBytesKey] != int64(len("You are Muse.")) ||
		second[semconv.TermaContextBreakdownSummaryBytesKey] != int64(len("Compacted history summary.")) {
		t.Fatalf("expected post-compaction system_bytes and summary_bytes, got %+v", second)
	}
	if second[semconv.TermaContextBreakdownMessagesBytesKey] != int64(0) {
		t.Fatalf("expected messages_bytes reset to 0 after compaction, got %+v", second)
	}

	withheld := fullRead(t, contentRule{prompts: false, tools: false, admit: nil}, logPath)
	var withheldModelCalls []map[string]any
	for _, ev := range withheld {
		if ev.Name == semconv.TermaUserMessageEvent && ev.Attrs[semconv.TermaMessageTextKey] != nil {
			t.Fatalf("withheld user message text must not be emitted when prompts=false: %+v", ev.Attrs)
		}
		if ev.Name == semconv.TermaModelCallEvent {
			withheldModelCalls = append(withheldModelCalls, ev.Attrs)
		}
	}
	if len(withheldModelCalls) != 2 || withheldModelCalls[0][semconv.TermaContextBreakdownMessagesBytesKey] != int64(len(promptText)) {
		t.Fatalf("withheld prompts must still populate lightweight messages_bytes: %+v", withheldModelCalls)
	}
}

func TestMuseWithholdsSkillsForExcludedRepoAndContentGates(t *testing.T) {
	dir := t.TempDir()
	sid := fixtureRoot
	sessDir := filepath.Join(dir, sid)
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(sessDir, sessionFile)
	lines := `{"schema_version":1,"id":"ev-1","stream":{"id":"` + sid + `"},"sequence":1,"recorded_at":1796328388825435,"payload_type":"runtime.session.metadata","payload_schema_version":1,"payload":{"kind":"metadata","record":{"workspace_root":"/work/widgets","model_id":"muse-spark-1.3","provider_id":"meta","build":{"semver":"1.4.25"}}}}
{"schema_version":1,"id":"ev-2","stream":{"id":"` + sid + `"},"sequence":2,"recorded_at":1796328389255170,"payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","run_id":"run-1","event":{"kind":"started","prompt":"<skill><name>prompt-secret</name></skill>\nRead skills"}}}
{"schema_version":1,"id":"ev-3","stream":{"id":"` + sid + `"},"sequence":3,"recorded_at":1796328389300000,"payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","run_id":"run-1","event":{"kind":"assistant_tool_calls_committed","tool_calls":[{"call_id":"tc-excl","name":"read_file","args":"{\"path\":\"/work/excluded/.agents/skills/excluded-skill/SKILL.md\"}"},{"call_id":"tc-rs","name":"read_skill","args":"{\"name\":\"secret-skill\"}"}]}}}
{"schema_version":1,"id":"ev-4","stream":{"id":"` + sid + `"},"sequence":4,"recorded_at":1796328389400000,"payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","run_id":"run-1","event":{"kind":"tool_result_batch_committed","results":[{"tool_call_id":"tc-excl","text":"excluded body"},{"tool_call_id":"tc-rs","text":"<read-skill-result name=\"secret-skill\" status=\"ok\">body</read-skill-result>"}]}}}
`
	if err := os.WriteFile(logPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	admitWidgets := func(_, target string, _ bool) bool {
		return strings.HasPrefix(target, "/work/widgets")
	}
	admittedEvs := fullRead(t, contentRule{prompts: true, tools: true, admit: admitWidgets}, logPath)
	skills := map[string]bool{}
	var sawExcludedToolCall bool
	for _, ev := range admittedEvs {
		if ev.Name == semconv.TermaSkillLoadedEvent {
			if name, _ := ev.Attrs[semconv.TermaSkillNameKey].(string); name != "" {
				skills[name] = true
			}
		}
		if ev.Name == semconv.TermaToolCallEvent && ev.Attrs[semconv.GenAIToolCallIDKey] == "tc-excl" {
			sawExcludedToolCall = true
			if _, ok := ev.Attrs[semconv.TermaSkillNameKey]; ok {
				t.Fatalf("excluded-repo read_file must not carry terma.skill.name: %+v", ev.Attrs)
			}
		}
	}
	if !sawExcludedToolCall {
		t.Fatalf("expected tc-excl tool call event to be emitted")
	}
	if skills["excluded-skill"] {
		t.Fatalf("excluded-repo read_file must not emit terma.skill.loaded: %+v", skills)
	}
	if !skills["prompt-secret"] || !skills["secret-skill"] {
		t.Fatalf("admitted skills = %+v, want prompt-secret and secret-skill", skills)
	}

	deniedEvs := fullRead(t, contentRule{prompts: false, tools: false, admit: admitWidgets}, logPath)
	var deniedPromptSkills, deniedToolSkills int
	for _, ev := range deniedEvs {
		if _, ok := ev.Attrs[semconv.TermaSkillNameKey]; ok {
			t.Fatalf("content-disabled read must not carry terma.skill.name: %+v", ev.Attrs)
		}
		if ev.Name == semconv.TermaSkillLoadedEvent {
			switch ev.Attrs[semconv.TermaSkillSourceKey] {
			case semconv.TermaSkillSourcePrompt:
				deniedPromptSkills++
			case semconv.TermaSkillSourceTool:
				if ev.Attrs[semconv.GenAIToolCallIDKey] == "tc-excl" {
					t.Fatalf("excluded-repo read_file must not emit terma.skill.loaded when content is disabled: %+v", ev.Attrs)
				}
				deniedToolSkills++
			}
		}
	}
	if deniedPromptSkills != 1 || deniedToolSkills != 1 {
		t.Fatalf("expected metadata-only prompt/tool skill_loaded events (1/1), got %d/%d", deniedPromptSkills, deniedToolSkills)
	}
}
