package grok

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestGrokHistoryContextWindowCompactionSkillsBytesAndAuxiliary(t *testing.T) {
	g := newGrokRig(t)
	skillFile := filepath.Join(g.collected, ".grok", "skills", "review", "SKILL.md")
	l := g.lines(sessA).
		user("<skill><name>deploy</name>run deploy steps</skill>\ncheck the build", 0).
		tool("call-skill-read", "read_file", map[string]any{"target_file": skillFile},
			map[string]any{"type": "ReadFile", "FileContent": map[string]any{"content": "# review skill instructions"}}, "").
		tool("call-skill-tool", "skill", map[string]any{"skill": "testing"},
			map[string]any{"type": "Text", "text": "loaded testing skill"}, "").
		reply("Checked build and ran checks.").
		done(prompt1, map[string]any{
			"inputTokens": 400, "outputTokens": 50, "totalTokens": 450, "modelCalls": 2,
			"modelUsage": map[string]any{
				"grok-4.7-build":      map[string]any{"inputTokens": 300, "outputTokens": 40, "totalTokens": 340, "modelCalls": 1, "costUsdTicks": 500000},
				"grok-4.7-build-fast": map[string]any{"inputTokens": 100, "outputTokens": 10, "totalTokens": 110, "modelCalls": 1, "costUsdTicks": 10000},
			},
		}).
		add(map[string]any{"sessionUpdate": "compaction_checkpoint"}).
		add(map[string]any{"sessionUpdate": "auto_compact_completed", "tokens_before": 95000, "tokens_after": 12000, "summary": "compacted summary body"}).
		user("follow-up after compaction", 1).
		reply("done").
		done(prompt2, usage("grok-4.7-build", 200, 20, 20000)).
		add(map[string]any{"sessionUpdate": "manual_compact_completed", "tokens_before": 15000, "tokens_after": 4000})

	g.session(g.collected, sessA, map[string]any{
		"context_window":       256000,
		"compaction_threshold": 200000,
	}, l.out...)

	recs := g.mustUpload(sessA)

	calls := named(recs, "grok_code.api_request")
	if len(calls) != 3 {
		t.Fatalf("api requests = %d, want 3", len(calls))
	}

	if calls[0].num(semconv.TermaContextWindowSizeKey) != 256000 || calls[0].num(semconv.TermaCompactionThresholdKey) != 200000 {
		t.Errorf("primary call context window = (%d, %d), want (256000, 200000)",
			calls[0].num(semconv.TermaContextWindowSizeKey), calls[0].num(semconv.TermaCompactionThresholdKey))
	}
	if calls[0].has(semconv.TermaModelCallCategoryKey) {
		t.Errorf("primary call model_call.category = %q, want omitted", calls[0].str(semconv.TermaModelCallCategoryKey))
	}
	if calls[0].num(semconv.TermaContextBreakdownMessagesBytesKey) <= 0 || calls[0].num(semconv.TermaContextBreakdownFilesBytesKey) <= 0 || calls[0].num(semconv.TermaContextBreakdownToolsBytesKey) <= 0 {
		t.Errorf("primary call missing byte counters: msg=%d files=%d tools=%d",
			calls[0].num(semconv.TermaContextBreakdownMessagesBytesKey), calls[0].num(semconv.TermaContextBreakdownFilesBytesKey), calls[0].num(semconv.TermaContextBreakdownToolsBytesKey))
	}

	if calls[1].str(semconv.TermaModelCallCategoryKey) != "auxiliary" {
		t.Errorf("secondary helper model call category = %q, want auxiliary", calls[1].str(semconv.TermaModelCallCategoryKey))
	}
	if calls[1].has(semconv.TermaContextBreakdownMessagesBytesKey) || calls[1].has(semconv.TermaContextBreakdownFilesBytesKey) {
		t.Errorf("auxiliary helper call should not carry main byte counters: %v", calls[1].attrs)
	}

	if calls[2].num(semconv.TermaContextBreakdownSummaryBytesKey) <= 0 {
		t.Errorf("post-compaction call missing summary_bytes: %v", calls[2].attrs)
	}
	if calls[2].num(semconv.TermaContextBreakdownMessagesBytesKey) >= calls[0].num(semconv.TermaContextBreakdownMessagesBytesKey) {
		t.Errorf("messages_bytes did not reset across compaction: before=%d after=%d",
			calls[0].num(semconv.TermaContextBreakdownMessagesBytesKey), calls[2].num(semconv.TermaContextBreakdownMessagesBytesKey))
	}
	if calls[2].num(semconv.TermaContextBreakdownFilesBytesKey) != 0 {
		t.Errorf("files_bytes should have reset to 0 across compaction, got %d", calls[2].num(semconv.TermaContextBreakdownFilesBytesKey))
	}

	comps := named(recs, semconv.TermaCompactionEvent)
	if len(comps) != 2 {
		t.Fatalf("terma.compaction count = %d, want 2", len(comps))
	}
	if comps[0].str(semconv.TermaCompactionTriggerKey) != "auto" ||
		comps[0].num(semconv.TermaCompactionPreTokensKey) != 95000 ||
		comps[0].num(semconv.TermaCompactionPostTokensKey) != 12000 ||
		comps[0].num(semconv.TermaContextWindowSizeKey) != 256000 ||
		comps[0].str(semconv.TermaCompactionItemIDKey) == "" {
		t.Errorf("auto compaction = %v", comps[0].attrs)
	}
	if comps[1].str(semconv.TermaCompactionTriggerKey) != "manual" ||
		comps[1].num(semconv.TermaCompactionPreTokensKey) != 15000 ||
		comps[1].num(semconv.TermaCompactionPostTokensKey) != 4000 {
		t.Errorf("manual compaction = %v", comps[1].attrs)
	}

	skills := named(recs, semconv.TermaSkillLoadedEvent)
	if len(skills) != 3 {
		t.Fatalf("terma.skill.loaded count = %d, want 3 (%+v)", len(skills), skills)
	}
	gotSkills := map[string]string{}
	for _, s := range skills {
		gotSkills[s.str(semconv.TermaSkillNameKey)] = s.str(semconv.TermaSkillSourceKey)
	}
	if gotSkills["deploy"] != "prompt" || gotSkills["review"] != "tool" || gotSkills["testing"] != "tool" {
		t.Errorf("skills = %v", gotSkills)
	}

	tools := named(recs, "grok_code.tool_result")
	if len(tools) != 2 || tools[0].str(semconv.TermaSkillNameKey) != "review" || tools[1].str(semconv.TermaSkillNameKey) != "testing" {
		t.Errorf("tool skill tagging = %+v", tools)
	}
}

func TestGrokHistoryOmitsUnknownContextWindowAndWithholdsRawText(t *testing.T) {
	g := newGrokRig(t)
	l := g.lines(sessB).
		user("SECRET-USER-TEXT", 0).
		reply("SECRET-ASSISTANT-TEXT").
		done(prompt1, usage("grok-4.7", 10, 5, 1000))
	g.session(g.collected, sessB, nil, l.out...)

	recs, err := g.readWith(sessB, agents.HistoryReadOptions{IncludeSupplemental: true})
	if err != nil {
		t.Fatal(err)
	}
	calls := named(recs, "grok_code.api_request")
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	if calls[0].has(semconv.TermaContextWindowSizeKey) || calls[0].has(semconv.TermaCompactionThresholdKey) {
		t.Errorf("unknown context window emitted: %v", calls[0].attrs)
	}
	if calls[0].num(semconv.TermaContextBreakdownMessagesBytesKey) <= 0 {
		t.Errorf("messages_bytes should be counted on api_request")
	}
	callText := sentText(calls)
	if strings.Contains(callText, "SECRET-USER-TEXT") || strings.Contains(callText, "SECRET-ASSISTANT-TEXT") {
		t.Errorf("raw payload leaked into api_request attributes")
	}
}

func TestGrokHistorySubagentIdentityAttribution(t *testing.T) {
	g := newGrokRig(t)
	parentDir := g.session(g.collected, sessA, nil,
		g.lines(sessA).user("main task", 0).reply("ok").done(prompt1, usage("grok-4.7", 10, 5, 1000)).out...)
	g.meta(parentDir, sessA, sessC, map[string]any{"subagent_type": "explore"})
	g.session(g.collected, sessC, map[string]any{"parent_session_id": sessA, "session_kind": "subagent"},
		g.lines(sessC).
			user("<skill><name>audit</name></skill>", 0).
			reply("found").
			done(prompt2, usage("grok-4.7", 20, 4, 2000)).
			add(map[string]any{"sessionUpdate": "auto_compact_completed", "tokens_before": 1000, "tokens_after": 300}).
			out...)

	recs := g.mustUpload(sessC)
	calls := named(recs, "grok_code.api_request")
	if len(calls) != 1 {
		t.Fatalf("subagent calls = %d, want 1", len(calls))
	}
	if calls[0].str(semconv.TermaAgentIDKey) != sessC ||
		calls[0].str(semconv.TermaAgentParentIDKey) != sessA ||
		!calls[0].attrs[semconv.TermaAgentIsSubagentKey].GetBoolValue() ||
		calls[0].str(semconv.GenAIAgentNameKey) != "explore" ||
		calls[0].str(semconv.TermaAgentTypeKey) != "explore" {
		t.Errorf("subagent api_request identity = %v", calls[0].attrs)
	}
	comps := named(recs, semconv.TermaCompactionEvent)
	if len(comps) != 1 || comps[0].str(semconv.TermaAgentIDKey) != sessC || !comps[0].attrs[semconv.TermaAgentIsSubagentKey].GetBoolValue() {
		t.Errorf("subagent compaction identity = %+v", comps)
	}
	skills := named(recs, semconv.TermaSkillLoadedEvent)
	if len(skills) != 1 || skills[0].str(semconv.TermaAgentIDKey) != sessC || skills[0].str(semconv.TermaAgentParentIDKey) != sessA || skills[0].str(semconv.TermaSkillTriggerKey) != semconv.TermaSkillTriggerNested {
		t.Errorf("subagent skill identity = %+v", skills)
	}
}

func TestGrokLiveHooksSkillLoadsAndSubagentIdentity(t *testing.T) {
	root, stateDir, sp := hookruntest.Project(t)
	run := func(fn func(context.Context, hookrun.Env) error, body string) {
		t.Helper()
		env := hookrun.Env{
			StateDir: stateDir,
			Now:      time.Now(),
			Cwd:      root,
			Stdin:    strings.NewReader(body),
			Policy:   hookruntest.Admitting(root),
			Spool:    sp,
			Version:  "test",
		}
		if err := fn(context.Background(), env); err != nil {
			t.Fatal(err)
		}
	}

	run(subagentStart, `{"session_id":"`+sessA+`","cwd":"`+hookruntest.InJSON(root)+`","subagentId":"`+sessC+`","subagentType":"scout"}`)
	run(userPromptSubmit, `{"session_id":"`+sessC+`","cwd":"`+hookruntest.InJSON(root)+`","promptId":"`+prompt1+`","subagentType":"scout","prompt":"<skill><name>lint</name></skill> run lint"}`)
	sessDir := filepath.Join(t.TempDir(), sessC)
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	updatesFile := filepath.Join(sessDir, grokUpdatesName)
	skillPath := filepath.Join(root, ".grok", "skills", "deploy", "SKILL.md")
	updates := strings.Join([]string{
		`{"timestamp_us":1700000000000000,"params":{"_meta":{"eventId":"` + sessC + `-1","promptId":"` + prompt1 + `"},"update":{"sessionUpdate":"tool_call","toolCallId":"call-9","_meta":{"x.ai/tool":{"name":"read_file","input":{"file_path":"` + hookruntest.InJSON(skillPath) + `"}}}}}}`,
		`{"timestamp_us":1700000001000000,"params":{"_meta":{"eventId":"` + sessC + `-2","promptId":"` + prompt1 + `"},"update":{"sessionUpdate":"tool_call_update","toolCallId":"call-9","status":"completed","rawOutput":{"type":"ReadFile"}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(updatesFile, []byte(updates), 0o600); err != nil {
		t.Fatal(err)
	}
	stopPayload := `{"session_id":"` + sessC + `","cwd":"` + hookruntest.InJSON(root) + `","subagentType":"scout","transcript_path":"` + hookruntest.InJSON(updatesFile) + `"}`
	run(stop, stopPayload)
	run(stop, stopPayload)

	for _, h := range grokHooks {
		if h.Event == "PostToolUse" && strings.Contains(h.Matcher, "read_file") {
			t.Errorf("PostToolUse matcher should not spawn on read_file: %q", h.Matcher)
		}
	}

	events := hookruntest.Spooled(t, sp)
	starts := hookruntest.Named(events, semconv.TermaSessionStartEvent)
	if len(starts) != 1 || starts[0].Attrs[semconv.TermaAgentIDKey] != sessC ||
		starts[0].Attrs[semconv.TermaAgentParentIDKey] != sessA ||
		starts[0].Attrs[semconv.TermaAgentIsSubagentKey] != true {
		t.Errorf("subagent start attrs = %+v", starts)
	}

	skills := hookruntest.Named(events, semconv.TermaSkillLoadedEvent)
	if len(skills) != 2 {
		t.Fatalf("live skills = %d, want 2 (%+v)", len(skills), skills)
	}
	if skills[0].Attrs[semconv.TermaSkillNameKey] != "lint" || skills[0].Attrs[semconv.TermaSkillSourceKey] != semconv.TermaSkillSourcePrompt ||
		skills[0].Attrs[semconv.TermaAgentIsSubagentKey] != true {
		t.Errorf("prompt skill = %+v", skills[0].Attrs)
	}
	if skills[1].Attrs[semconv.TermaSkillNameKey] != "deploy" || skills[1].Attrs[semconv.TermaSkillSourceKey] != semconv.TermaSkillSourceTool ||
		skills[1].Attrs[semconv.TermaAgentIDKey] != sessC || skills[1].Attrs[semconv.TermaTurnIDKey] != prompt1 {
		t.Errorf("tool skill = %+v", skills[1].Attrs)
	}
}

func TestGrokTwoTurnSyntheticPromptNotInSystemBytes(t *testing.T) {
	g := newGrokRig(t)
	l := g.lines(sessA).
		add(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"content":       map[string]any{"type": "text", "text": "synthetic turn 1"},
			"_meta":         map[string]any{"syntheticPrompt": true},
		}).
		reply("reply 1").
		done(prompt1, usage("grok-4.7-build", 100, 10, 10000)).
		add(map[string]any{
			"sessionUpdate": "user_message_chunk",
			"content":       map[string]any{"type": "text", "text": "synthetic turn 2"},
			"_meta":         map[string]any{"syntheticPrompt": true},
		}).
		reply("reply 2").
		done(prompt2, usage("grok-4.7-build", 200, 20, 20000))

	g.session(g.collected, sessA, nil, l.out...)
	calls := named(g.mustUpload(sessA), "grok_code.api_request")
	if len(calls) != 2 {
		t.Fatalf("api requests = %d, want 2", len(calls))
	}
	for i, c := range calls {
		if got := c.num(semconv.TermaContextBreakdownSystemBytesKey); got != 0 {
			t.Fatalf("turn %d system_bytes = %d, want 0", i+1, got)
		}
		if got := c.num(semconv.TermaContextBreakdownMessagesBytesKey); got <= 0 {
			t.Fatalf("turn %d messages_bytes = %d, want > 0", i+1, got)
		}
	}
}
