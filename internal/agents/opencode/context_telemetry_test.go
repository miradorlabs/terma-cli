//go:build !windows

package opencode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestOpenCodeV1AndV2HistoryContextTelemetry(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1, ddlV2a, ddlV2bExtra)

	skillPath := filepath.Join(repo, ".opencode", "skills", "review", "SKILL.md")
	f.v1Session("ses_v1", "", repo, "Context telemetry session", t0)
	f.v1Msg("ses_v1", "u1", t0+10, obj{
		"role": "user", "agent": "build",
		"model": obj{"modelID": "claude-sonnet-4", "providerID": "anthropic", "limit": obj{"context": 200000, "compaction": 160000}},
		"time":  obj{"created": t0 + 10},
	})
	f.v1Part("ses_v1", "u1", "p1", t0+10, obj{"type": "text", "text": "<skill><name>deploy</name></skill>\ncheck tests"})
	f.v1Msg("ses_v1", "a1", t0+20, obj{
		"role": "assistant", "parentID": "u1", "modelID": "claude-sonnet-4", "providerID": "anthropic",
		"mode": "build", "finish": "stop", "cost": 0.01,
		"tokens": obj{"input": 500, "output": 80, "reasoning": 0, "cache": obj{"read": 100, "write": 0}},
		"path":   obj{"cwd": repo}, "time": obj{"created": t0 + 20, "completed": t0 + 30},
	})
	f.v1Part("ses_v1", "a1", "t1", t0+21, obj{
		"type": "tool", "callID": "call_read", "tool": "read",
		"state": obj{
			"status": "completed",
			"input":  obj{"filePath": skillPath},
			"output": "# review skill body",
			"time":   obj{"start": t0 + 21, "end": t0 + 22},
		},
	})
	f.v1Part("ses_v1", "a1", "t2", t0+23, obj{
		"type": "tool", "callID": "call_skill", "tool": "skill",
		"state": obj{
			"status": "completed",
			"input":  obj{"name": "testing"},
			"output": "loaded testing",
			"time":   obj{"start": t0 + 23, "end": t0 + 24},
		},
	})
	f.v1Part("ses_v1", "a1", "txt1", t0+25, obj{"type": "text", "text": "All checks look good."})

	f.v1Msg("ses_v1", "u_comp", t0+100, obj{"role": "user", "time": obj{"created": t0 + 100}})
	f.v1Part("ses_v1", "u_comp", "pc1", t0+100, obj{"type": "compaction", "auto": true, "pre_tokens": 150000, "post_tokens": 18000})
	f.v1Msg("ses_v1", "a_comp", t0+110, obj{
		"role": "assistant", "parentID": "u_comp", "modelID": "claude-sonnet-4", "providerID": "anthropic",
		"summary": true, "finish": "stop", "cost": 0.002,
		"tokens": obj{"input": 1000, "output": 200},
		"path":   obj{"cwd": repo}, "time": obj{"created": t0 + 110, "completed": t0 + 120},
	})
	f.v1Part("ses_v1", "a_comp", "txt_comp", t0+115, obj{"type": "text", "text": "Compacted conversation summary"})

	f.v1Msg("ses_v1", "u2", t0+200, obj{"role": "user", "time": obj{"created": t0 + 200}})
	f.v1Part("ses_v1", "u2", "p2", t0+200, obj{"type": "text", "text": "continue"})
	f.v1Msg("ses_v1", "a2", t0+210, obj{
		"role": "assistant", "parentID": "u2", "modelID": "claude-sonnet-4", "providerID": "anthropic",
		"finish": "stop", "cost": 0.005,
		"tokens": obj{"input": 300, "output": 40},
		"path":   obj{"cwd": repo}, "time": obj{"created": t0 + 210, "completed": t0 + 220},
	})
	f.v1Part("ses_v1", "a2", "txt2", t0+215, obj{"type": "text", "text": "done"})

	f.v2Session("ses_v2", "", repo, "V2 session", t0, nil)
	v2SystemPrompt := "You are a helpful coding assistant."
	f.v2Msg("ses_v2", "sys1", "system", 1, t0+5, obj{"text": v2SystemPrompt})
	f.v2Msg("ses_v2", "u1", "user", 2, t0+10, obj{"text": "hi", "model": obj{"id": "gpt-5", "providerID": "openai"}})
	f.v2Msg("ses_v2", "a1", "assistant", 3, t0+20, obj{
		"finish": "stop", "model": obj{"id": "gpt-5", "providerID": "openai"},
		"tokens":  obj{"input": 100, "output": 20},
		"content": []obj{{"type": "text", "text": "hello"}},
		"time":    obj{"created": t0 + 20, "completed": t0 + 30},
	})
	f.v2Msg("ses_v2", "sys2", "system", 4, t0+32, obj{"text": v2SystemPrompt})
	f.v2Msg("ses_v2", "u2", "user", 5, t0+34, obj{"text": "second turn", "model": obj{"id": "gpt-5", "providerID": "openai"}})
	f.v2Msg("ses_v2", "a2", "assistant", 6, t0+36, obj{
		"finish": "stop", "model": obj{"id": "gpt-5", "providerID": "openai"},
		"tokens":  obj{"input": 120, "output": 25},
		"content": []obj{{"type": "text", "text": "hello again"}},
		"time":    obj{"created": t0 + 36, "completed": t0 + 38},
	})
	f.v2Msg("ses_v2", "c1", "compaction", 7, t0+40, obj{
		"status": "completed", "reason": "manual", "summary": "v2 compact summary",
		"preTokens": 80000, "postTokens": 9000,
		"model":  obj{"id": "gpt-5", "providerID": "openai", "limit": obj{"context": 128000}},
		"tokens": obj{"input": 500, "output": 100},
		"time":   obj{"created": t0 + 40, "completed": t0 + 50},
	})

	f.v1Session("ses_child", "ses_v1", repo, "Child", t0+300)
	f.v1Msg("ses_child", "cu1", t0+310, obj{"role": "user", "agent": "explore", "time": obj{"created": t0 + 310}})
	f.v1Part("ses_child", "cu1", "cp1", t0+310, obj{"type": "text", "text": "find files"})
	f.v1Msg("ses_child", "ca1", t0+320, obj{
		"role": "assistant", "parentID": "cu1", "modelID": "claude-sonnet-4", "providerID": "anthropic",
		"agent": "explore", "finish": "stop", "tokens": obj{"input": 50, "output": 10},
		"path": obj{"cwd": repo}, "time": obj{"created": t0 + 320, "completed": t0 + 330},
	})
	f.v1Part("ses_child", "ca1", "ctxt1", t0+325, obj{"type": "text", "text": "found"})
	f.close()

	c1 := mustRead(t, f.path, "ses_v1", nil)
	spanByCall := map[string]*tracepb.Span{}
	for _, s := range c1.spans {
		if id := attrStr(s.Attributes, "opencode.call.id"); id != "" {
			spanByCall[id] = s
		}
	}
	a1 := spanByCall["a1"]
	if a1 == nil {
		t.Fatal("missing a1 span")
	}
	if v, ok := attr(a1.Attributes, semconv.TermaContextWindowKey); !ok || v.GetIntValue() != 200000 {
		t.Errorf("a1 window = %v (%v), want 200000", v, ok)
	}
	if v, ok := attr(a1.Attributes, semconv.TermaCompactionThresholdKey); !ok || v.GetIntValue() != 160000 {
		t.Errorf("a1 compaction_threshold = %v (%v), want 160000", v, ok)
	}
	if v, _ := attr(a1.Attributes, semconv.TermaContextBreakdownMessagesBytesKey); v.GetIntValue() <= 0 {
		t.Errorf("a1 messages_bytes missing")
	}
	if attrStr(a1.Attributes, semconv.TermaCallCategoryKey) != semconv.TermaCallCategoryConversation {
		t.Errorf("primary call category = %q, want conversation", attrStr(a1.Attributes, semconv.TermaCallCategoryKey))
	}

	acomp := spanByCall["a_comp"]
	if acomp == nil || attrStr(acomp.Attributes, semconv.TermaCallCategoryKey) != semconv.TermaCallCategoryAuxiliary {
		t.Fatalf("compaction span missing auxiliary category: %v", acomp)
	}
	if _, ok := attr(acomp.Attributes, semconv.TermaContextBreakdownMessagesBytesKey); ok {
		t.Errorf("compaction auxiliary span must not carry main byte counters")
	}

	a2 := spanByCall["a2"]
	if v, ok := attr(a2.Attributes, semconv.TermaContextBreakdownSummaryBytesKey); !ok || v.GetIntValue() <= 0 {
		t.Errorf("post-compaction a2 missing summary_bytes: %v", a2.Attributes)
	}
	if v, ok := attr(a2.Attributes, semconv.TermaContextBreakdownFilesBytesKey); !ok || v.GetIntValue() != 0 {
		t.Errorf("files_bytes should have reset to 0 on compaction, got %v (%v)", v, ok)
	}

	var comps, skills []*logspb.LogRecord
	for _, lr := range c1.supp {
		switch lr.EventName {
		case semconv.TermaCompactionEvent:
			comps = append(comps, lr)
		case semconv.TermaSkillLoadedEvent:
			skills = append(skills, lr)
		}
	}
	if len(comps) != 1 || attrStr(comps[0].Attributes, semconv.TermaCompactionTriggerKey) != "auto" || attrStr(comps[0].Attributes, semconv.TermaCompactionItemIDKey) == "" {
		t.Fatalf("v1 compactions = %+v", comps)
	}
	if v, _ := attr(comps[0].Attributes, semconv.TermaCompactionPreTokensKey); v.GetIntValue() != 150000 {
		t.Errorf("v1 pre_tokens = %v, want 150000", v)
	}
	if v, _ := attr(comps[0].Attributes, semconv.TermaCompactionPostTokensKey); v.GetIntValue() != 18000 {
		t.Errorf("v1 post_tokens = %v, want 18000", v)
	}

	gotSkills := map[string]string{}
	for _, s := range skills {
		gotSkills[attrStr(s.Attributes, semconv.TermaSkillNameKey)] = attrStr(s.Attributes, semconv.TermaSkillSourceKey)
	}
	if gotSkills["deploy"] != "prompt" || gotSkills["review"] != "tool" || gotSkills["testing"] != "tool" {
		t.Errorf("v1 skills = %v", gotSkills)
	}

	c2 := mustRead(t, f.path, "ses_v2", nil)
	v2Calls := map[string]*tracepb.Span{}
	for _, s := range c2.spans {
		if id := attrStr(s.Attributes, "opencode.call.id"); id != "" {
			v2Calls[id] = s
		}
	}
	if _, ok := attr(v2Calls["a1"].Attributes, semconv.TermaContextWindowKey); ok {
		t.Errorf("unknown context_window should be omitted before seen")
	}
	if v, _ := attr(v2Calls["a1"].Attributes, semconv.TermaContextBreakdownSystemBytesKey); v.GetIntValue() != int64(len(v2SystemPrompt)) {
		t.Errorf("v2 a1 system_bytes = %v, want %d", v, len(v2SystemPrompt))
	}
	if v, _ := attr(v2Calls["a2"].Attributes, semconv.TermaContextBreakdownSystemBytesKey); v.GetIntValue() != int64(len(v2SystemPrompt)) {
		t.Errorf("v2 a2 system_bytes = %v, want %d (must not accumulate across turns)", v, len(v2SystemPrompt))
	}
	if attrStr(v2Calls["compaction:c1"].Attributes, semconv.TermaCallCategoryKey) != semconv.TermaCallCategoryAuxiliary {
		t.Errorf("v2 compaction not marked auxiliary")
	}
	if v, _ := attr(v2Calls["compaction:c1"].Attributes, semconv.TermaContextWindowKey); v.GetIntValue() != 128000 {
		t.Errorf("v2 compaction window = %v, want 128000", v)
	}

	child := mustRead(t, f.path, "ses_child", func(p string) bool { return p == "ses_v1" })
	if len(child.spans) != 1 {
		t.Fatalf("child spans = %d, want 1", len(child.spans))
	}
	ca := child.spans[0].Attributes
	if attrStr(ca, semconv.TermaAgentIDKey) != "ses_child" ||
		attrStr(ca, semconv.TermaAgentParentIDKey) != "ses_v1" ||
		attrStr(ca, semconv.GenAIAgentNameKey) != "explore" ||
		attrStr(ca, semconv.TermaAgentTypeKey) != "explore" {
		t.Errorf("child identity attrs = %v", ca)
	}
	if v, ok := attr(ca, semconv.TermaAgentIsSubagentKey); !ok || !v.GetBoolValue() {
		t.Errorf("child missing terma.agent.is_subagent=true")
	}
}

func TestOpenCodeLivePluginContextTelemetryViaNode(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	var (
		mu      sync.Mutex
		spans   []map[string]any
		records []map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if json.Unmarshal(body, &payload) == nil {
			mu.Lock()
			if r.URL.Path == "/v1/traces" {
				for _, rs := range anySlice(payload["resourceSpans"]) {
					for _, ss := range anySlice(anyMap(rs)["scopeSpans"]) {
						for _, sp := range anySlice(anyMap(ss)["spans"]) {
							spans = append(spans, anyMap(sp))
						}
					}
				}
			}
			if r.URL.Path == "/v1/logs" {
				for _, rl := range anySlice(payload["resourceLogs"]) {
					for _, sl := range anySlice(anyMap(rl)["scopeLogs"]) {
						for _, lr := range anySlice(anyMap(sl)["logRecords"]) {
							records = append(records, anyMap(lr))
						}
					}
				}
			}
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	dir := t.TempDir()
	hookScript := filepath.Join(dir, "noop-hook.sh")
	if err := os.WriteFile(hookScript, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rendered, err := renderPlugin(opencodeConfig{
		Endpoint:           srv.URL,
		Signals:            []string{"traces", "logs"},
		IncludePrompts:     false,
		IncludeToolContent: false,
		HookCommand:        []string{hookScript},
	})
	if err != nil {
		t.Fatal(err)
	}
	pluginPath := filepath.Join(dir, "terma.mjs")
	if err := os.WriteFile(pluginPath, rendered, 0o600); err != nil {
		t.Fatal(err)
	}
	driverPath := filepath.Join(dir, "driver.mjs")
	driver := `
import plugin from "./terma.mjs";
const h = await plugin.server({});
await h.event({ event: { id: "e1", type: "session.created", properties: { info: { id: "ses_live", parentID: "ses_parent", directory: "/repo", version: "1.19.6", title: "New session - 2026-11-25T00:00:00.000Z", time: { created: 1000 } } } } });
await h["chat.params"]({ sessionID: "ses_live", agent: "build", message: { id: "u1" }, model: { id: "claude-sonnet-4", providerID: "anthropic", limit: { context: 200000, compaction: 160000 } } });
await h["chat.message"]({ sessionID: "ses_live", messageID: "u1", agent: "explore" }, { message: { id: "u1", agent: "explore", time: { created: 1100 } }, parts: [{ type: "text", text: "<skill><name>deploy</name></skill> run check" }] });
await h.event({ event: { id: "e2", type: "message.part.updated", properties: { part: { id: "p_tool", sessionID: "ses_live", messageID: "a1", callID: "c1", type: "tool", tool: "read", state: { status: "completed", input: { filePath: "/repo/.opencode/skills/audit/SKILL.md" }, output: "audit skill content", time: { start: 1150, end: 1160 } } } } } });
await h.event({ event: { id: "e3", type: "message.part.updated", properties: { part: { id: "p_txt", sessionID: "ses_live", messageID: "a1", type: "text", text: "finished audit" } } } });
await h.event({ event: { id: "e4", type: "message.updated", properties: { info: { id: "a1", sessionID: "ses_live", role: "assistant", parentID: "u1", modelID: "claude-sonnet-4", providerID: "anthropic", agent: "explore", finish: "stop", tokens: { input: 100, output: 20 }, time: { created: 1140, completed: 1200 } } } } });
await h.event({ event: { id: "e5", type: "message.part.updated", properties: { part: { id: "p_comp", sessionID: "ses_live", messageID: "uc1", type: "compaction", auto: true, pre_tokens: 150000, post_tokens: 12000 } } } });
await h.event({ event: { id: "e6", type: "message.part.updated", properties: { part: { id: "p_ctxt", sessionID: "ses_live", messageID: "ac1", type: "text", text: "compacted summary" } } } });
await h.event({ event: { id: "e7", type: "message.updated", properties: { info: { id: "ac1", sessionID: "ses_live", role: "assistant", parentID: "uc1", modelID: "claude-sonnet-4", providerID: "anthropic", summary: true, finish: "stop", tokens: { input: 500, output: 100 }, time: { created: 1300, completed: 1350 } } } } });
await h["chat.params"]({ sessionID: "ses_live", agent: "title", message: { id: "t1" }, model: { id: "claude-haiku", providerID: "anthropic" } });
await h.dispose();
`
	if err := os.WriteFile(driverPath, []byte(driver), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), nodeBin, driverPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node driver failed: %v\n%s", err, string(out))
	}

	mu.Lock()
	defer mu.Unlock()

	attrsOf := func(item map[string]any) map[string]any {
		out := map[string]any{}
		for _, raw := range anySlice(item["attributes"]) {
			kv := anyMap(raw)
			k, _ := kv["key"].(string)
			val := anyMap(kv["value"])
			for _, field := range []string{"stringValue", "intValue", "doubleValue", "boolValue"} {
				if v, ok := val[field]; ok {
					out[k] = v
					break
				}
			}
		}
		return out
	}

	var foundMain, foundComp, foundTitle bool
	for _, sp := range spans {
		a := attrsOf(sp)
		switch a["opencode.call.id"] {
		case "a1":
			foundMain = true
			if a[semconv.TermaContextWindowKey] != "200000" || a[semconv.TermaCompactionThresholdKey] != "160000" {
				t.Errorf("live a1 context window = %v", a)
			}
			if a[semconv.TermaAgentIDKey] != "ses_live" || a[semconv.TermaAgentParentIDKey] != "ses_parent" || a[semconv.TermaAgentIsSubagentKey] != true || a[semconv.TermaAgentTypeKey] != "explore" || a[semconv.GenAIAgentNameKey] != "explore" {
				t.Errorf("live a1 identity = %v", a)
			}
			if a[semconv.TermaCallCategoryKey] != semconv.TermaCallCategoryConversation {
				t.Errorf("live a1 call category = %v", a)
			}
			if a[semconv.TermaContextBreakdownMessagesBytesKey] == nil || a[semconv.TermaContextBreakdownFilesBytesKey] == nil || a[semconv.TermaContextBreakdownSystemBytesKey] == nil || a[semconv.TermaContextBreakdownToolsBytesKey] == nil || a[semconv.TermaContextBreakdownSummaryBytesKey] == nil {
				t.Errorf("live a1 byte counters missing: %v", a)
			}
		case "ac1":
			foundComp = true
			if a[semconv.TermaCallCategoryKey] != semconv.TermaCallCategoryAuxiliary || a["opencode.compaction.reason"] != "auto" {
				t.Errorf("live compaction span = %v", a)
			}
			if a[semconv.TermaContextBreakdownMessagesBytesKey] != nil {
				t.Errorf("live compaction span must not carry main bytes: %v", a)
			}
		case "title:t1":
			foundTitle = true
			if a[semconv.TermaCallCategoryKey] != semconv.TermaCallCategoryAuxiliary {
				t.Errorf("live title span missing auxiliary category: %v", a)
			}
		}
	}
	if !foundMain || !foundComp || !foundTitle {
		t.Fatalf("missing spans: main=%v comp=%v title=%v (total %d)", foundMain, foundComp, foundTitle, len(spans))
	}

	var compEvs int
	var promptSkillCount, toolSkillCount int
	for _, lr := range records {
		a := attrsOf(lr)
		switch a["event.name"] {
		case semconv.TermaCompactionEvent:
			compEvs++
			if a[semconv.TermaCompactionTriggerKey] != "auto" || a[semconv.TermaCompactionPreTokensKey] != "150000" || a[semconv.TermaCompactionPostTokensKey] != "12000" || a[semconv.TermaCompactionItemIDKey] == "" {
				t.Errorf("live terma.compaction = %v", a)
			}
		case semconv.TermaSkillLoadedEvent:
			if a[semconv.TermaSkillNameKey] != nil {
				t.Errorf("terma.skill.name leaked when content capture disabled: %v", a)
			}
			if a[semconv.TermaSkillTriggerKey] != semconv.TermaSkillTriggerNested {
				t.Errorf("live skill trigger = %v, want nested", a[semconv.TermaSkillTriggerKey])
			}
			switch a[semconv.TermaSkillSourceKey] {
			case "prompt":
				promptSkillCount++
			case "tool":
				toolSkillCount++
			}
		}
	}
	if compEvs != 1 {
		t.Errorf("live compaction records = %d, want 1", compEvs)
	}
	if promptSkillCount != 1 || toolSkillCount != 1 {
		t.Errorf("live redacted skill counts = (prompt=%d, tool=%d), want (1, 1)", promptSkillCount, toolSkillCount)
	}
	if raw, _ := json.Marshal(spans); strings.Contains(string(raw), "audit skill content") || strings.Contains(string(raw), "finished audit") {
		t.Errorf("raw payload leaked into spans when content capture disabled")
	}
}

func TestOpenCodeContractVectorsViaNode(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	vectorsPath, err := filepath.Abs(filepath.Join("..", "internal", "contexttelemetry", "testdata", "contract_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	pluginSrc, err := os.ReadFile(filepath.Join("plugin", "terma.js"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	harnessPath := filepath.Join(dir, "harness.mjs")
	harness := string(pluginSrc) + "\nexport const __test = { normalizeTrigger, extractSkillFromPath, extractPromptSkills, extractToolSkill };\n"
	if err := os.WriteFile(harnessPath, []byte(harness), 0o600); err != nil {
		t.Fatal(err)
	}
	runnerPath := filepath.Join(dir, "check.mjs")
	runner := `
import fs from "node:fs";
import assert from "node:assert/strict";
import { __test } from "./harness.mjs";
const vec = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
for (const tc of vec.compaction_triggers) {
  assert.equal(__test.normalizeTrigger(tc.raw), tc.want, "trigger: " + tc.raw);
}
for (const tc of vec.skill_paths) {
  assert.equal(__test.extractSkillFromPath(tc.path), tc.want, "path: " + tc.path);
}
for (const tc of vec.prompt_skills) {
  assert.deepEqual(__test.extractPromptSkills(tc.text), tc.want, "prompt: " + tc.text);
}
for (const tc of vec.tool_skills) {
  assert.equal(__test.extractToolSkill(tc.tool, tc.input, []), tc.want, "tool: " + tc.tool);
}
`
	if err := os.WriteFile(runnerPath, []byte(runner), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), nodeBin, runnerPath, vectorsPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("opencode contract vectors failed: %v\n%s", err, string(out))
	}
}

func anySlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func anyMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
