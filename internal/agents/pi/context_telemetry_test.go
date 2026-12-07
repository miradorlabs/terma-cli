package pi

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestPiHistoryContextTelemetry(t *testing.T) {
	path := hWrite(t, t.TempDir(),
		hHeader(""),
		`{"type":"model_change","id":"m1","parentId":null,"timestamp":"2026-11-27T15:34:35.900Z","provider":"anthropic","modelId":"claude-sonnet-4","contextWindow":200000,"compactionThreshold":160000}`,
		`{"type":"message","id":"sys1","parentId":"m1","timestamp":"2026-11-27T15:34:35.910Z","message":{"role":"system","content":"You are Pi."}}`,
		`{"type":"message","id":"u1","parentId":"sys1","timestamp":"2026-11-27T15:34:35.920Z","message":{"role":"user","content":"/skill:deploy please"}}`,
		`{"type":"custom_message","id":"cm1","parentId":"u1","timestamp":"2026-11-27T15:34:35.930Z","customType":"skill","details":{"name":"audit"},"content":"<skill><name>review</name></skill>"}`,
		`{"type":"message","id":"a1","parentId":"cm1","timestamp":"2026-11-27T15:34:35.940Z","message":{"role":"assistant","content":[{"type":"text","text":"Reading skill."},{"type":"toolCall","id":"c1","name":"read","arguments":{"path":"/repo/.pi/skills/release/SKILL.md"}},{"type":"toolCall","id":"c2","name":"bash","arguments":{"command":"echo hi"}}],"provider":"anthropic","model":"claude-sonnet-4","stopReason":"toolUse","timestamp":1795793675940}}`,
		`{"type":"message","id":"t1","parentId":"a1","timestamp":"2026-11-27T15:34:35.950Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"read","content":"skill body contents","isError":false,"durationMs":5,"timestamp":1795793675950}}`,
		`{"type":"message","id":"t2","parentId":"t1","timestamp":"2026-11-27T15:34:35.960Z","message":{"role":"toolResult","toolCallId":"c2","toolName":"bash","content":"hi\n","isError":false,"durationMs":3,"timestamp":1795793675960}}`,
		`{"type":"message","id":"a2","parentId":"t2","timestamp":"2026-11-27T15:34:35.970Z","message":{"role":"assistant","content":[{"type":"text","text":"Done reading."}],"provider":"anthropic","model":"claude-sonnet-4","stopReason":"stop","timestamp":1795793675970}}`,
		`{"type":"compaction","id":"k1","parentId":"a2","timestamp":"2026-11-27T15:34:36.000Z","reason":"threshold","summary":"Compacted summary text.","tokensBefore":158000,"tokensAfter":12000,"usage":{"input":1000,"output":200}}`,
		`{"type":"usage","id":"w1","parentId":"k1","timestamp":"2026-11-27T15:34:36.050Z","kind":"cache_warm","provider":"anthropic","model":"claude-haiku","usage":{"input":50,"cacheRead":20}}`,
		`{"type":"message","id":"u2","parentId":"k1","timestamp":"2026-11-27T15:34:36.100Z","message":{"role":"user","content":"After compact"}}`,
		`{"type":"message","id":"a3","parentId":"u2","timestamp":"2026-11-27T15:34:36.200Z","message":{"role":"assistant","content":[{"type":"text","text":"Fresh reply."}],"provider":"anthropic","model":"claude-sonnet-4","stopReason":"stop","timestamp":1795793676200}}`,
		`{"type":"message","id":"u_branch","parentId":"u1","timestamp":"2026-11-27T15:34:36.300Z","message":{"role":"user","content":"Alternate branch"}}`,
		`{"type":"message","id":"a_branch","parentId":"u_branch","timestamp":"2026-11-27T15:34:36.400Z","message":{"role":"assistant","content":[{"type":"text","text":"Branch reply"}],"provider":"anthropic","model":"claude-sonnet-4","stopReason":"stop","timestamp":1795793676400}}`,
	)
	out, err := hRead(t, path, hSID, true)
	if err != nil {
		t.Fatal(err)
	}

	spanByCall := func(callID string) *tracepb.Span {
		for _, s := range out.spans {
			if hAttr(s.Attributes, "pi.call.id").GetStringValue() == callID && hAttr(s.Attributes, "gen_ai.operation.name").GetStringValue() == "chat" {
				return s
			}
		}
		return nil
	}

	a2 := spanByCall("a2")
	if a2 == nil {
		t.Fatal("missing a2 chat span")
	}
	if got := hAttr(a2.Attributes, semconv.TermaContextWindowSizeKey).GetIntValue(); got != 200000 {
		t.Errorf("a2 context_window = %d, want 200000", got)
	}
	if got := hAttr(a2.Attributes, semconv.TermaCompactionThresholdKey).GetIntValue(); got != 160000 {
		t.Errorf("a2 compaction_threshold = %d, want 160000", got)
	}
	if got := hAttr(a2.Attributes, semconv.TermaModelCallCategoryKey); got != nil {
		t.Errorf("a2 model_call.category = %q, want omitted", got.GetStringValue())
	}
	if got := hAttr(a2.Attributes, semconv.TermaContextBreakdownSystemBytesKey).GetIntValue(); got != int64(len("You are Pi.")) {
		t.Errorf("a2 system_bytes = %d, want %d", got, len("You are Pi."))
	}
	if got := hAttr(a2.Attributes, semconv.TermaContextBreakdownFilesBytesKey).GetIntValue(); got != int64(len("skill body contents")) {
		t.Errorf("a2 files_bytes = %d, want %d", got, len("skill body contents"))
	}
	if got := hAttr(a2.Attributes, semconv.TermaContextBreakdownToolsBytesKey).GetIntValue(); got <= 0 {
		t.Errorf("a2 tools_bytes = %d, want > 0", got)
	}
	if got := hAttr(a2.Attributes, semconv.TermaContextBreakdownMessagesBytesKey).GetIntValue(); got <= 0 {
		t.Errorf("a2 messages_bytes = %d, want > 0", got)
	}

	k1 := spanByCall("k1")
	if k1 == nil {
		t.Fatal("missing compaction span k1")
	}
	if got := hAttr(k1.Attributes, semconv.TermaModelCallCategoryKey).GetStringValue(); got != "auxiliary" {
		t.Errorf("k1 category = %q, want auxiliary", got)
	}
	if got := hAttr(k1.Attributes, semconv.TermaCompactionTriggerKey).GetStringValue(); got != semconv.TermaCompactionTriggerAuto {
		t.Errorf("k1 trigger = %q, want auto", got)
	}
	if got := hAttr(k1.Attributes, semconv.TermaCompactionPreTokensKey).GetIntValue(); got != 158000 {
		t.Errorf("k1 pre_tokens = %d, want 158000", got)
	}
	if got := hAttr(k1.Attributes, semconv.TermaCompactionPostTokensKey).GetIntValue(); got != 12000 {
		t.Errorf("k1 post_tokens = %d, want 12000", got)
	}
	if hAttr(k1.Attributes, semconv.TermaContextBreakdownMessagesBytesKey) != nil {
		t.Errorf("compaction span should not carry main message bytes")
	}

	w1 := spanByCall("w1")
	if w1 == nil {
		t.Fatal("missing spend span w1")
	}
	if got := hAttr(w1.Attributes, semconv.TermaModelCallCategoryKey).GetStringValue(); got != "auxiliary" {
		t.Errorf("w1 category = %q, want auxiliary", got)
	}
	if hAttr(w1.Attributes, semconv.TermaContextBreakdownMessagesBytesKey) != nil {
		t.Errorf("spend span should not carry main byte counters")
	}

	a3 := spanByCall("a3")
	if a3 == nil {
		t.Fatal("missing post-compaction span a3")
	}
	if got := hAttr(a3.Attributes, semconv.TermaContextBreakdownSystemBytesKey).GetIntValue(); got != int64(len("You are Pi.")) {
		t.Errorf("a3 system_bytes = %d, want preserved system bytes", got)
	}
	if got := hAttr(a3.Attributes, semconv.TermaContextBreakdownSummaryBytesKey).GetIntValue(); got != int64(len("Compacted summary text.")) {
		t.Errorf("a3 summary_bytes = %d, want %d", got, len("Compacted summary text."))
	}
	if hAttr(a3.Attributes, semconv.TermaContextBreakdownFilesBytesKey).GetIntValue() != 0 || hAttr(a3.Attributes, semconv.TermaContextBreakdownToolsBytesKey).GetIntValue() != 0 {
		t.Errorf("a3 should have reset files/tools bytes to 0 after compaction")
	}
	wantA3Msg := int64(len("After compact") + len("Fresh reply."))
	if got := hAttr(a3.Attributes, semconv.TermaContextBreakdownMessagesBytesKey).GetIntValue(); got != wantA3Msg {
		t.Errorf("a3 messages_bytes = %d, want %d", got, wantA3Msg)
	}

	aBranch := spanByCall("a_branch")
	if aBranch == nil {
		t.Fatal("missing branch span a_branch")
	}
	if hAttr(aBranch.Attributes, semconv.TermaContextBreakdownSummaryBytesKey).GetIntValue() != 0 || hAttr(aBranch.Attributes, semconv.TermaContextBreakdownFilesBytesKey).GetIntValue() != 0 {
		t.Errorf("a_branch leaked state from sibling branch")
	}

	readSpan := out.span("execute_tool read")
	if readSpan == nil {
		t.Fatal("missing execute_tool read span")
	}
	if got := hAttr(readSpan.Attributes, semconv.TermaSkillNameKey).GetStringValue(); got != "release" {
		t.Errorf("read skill name = %q, want release", got)
	}
	if got := hAttr(readSpan.Attributes, semconv.TermaSkillSourceKey).GetStringValue(); got != semconv.TermaSkillSourceTool {
		t.Errorf("read skill source = %q, want tool", got)
	}

	var compLogs []*logspb.LogRecord
	skills := map[string]string{}
	for _, r := range out.supp {
		switch r.EventName {
		case semconv.TermaCompactionEvent:
			compLogs = append(compLogs, r)
		case semconv.TermaSkillLoadedEvent:
			skills[hAttr(r.Attributes, semconv.TermaSkillNameKey).GetStringValue()] = hAttr(r.Attributes, semconv.TermaSkillSourceKey).GetStringValue()
		}
	}
	if len(compLogs) != 1 {
		t.Fatalf("compaction supplemental logs = %d, want 1", len(compLogs))
	}
	if got := hAttr(compLogs[0].Attributes, semconv.TermaCompactionTriggerKey).GetStringValue(); got != semconv.TermaCompactionTriggerAuto {
		t.Errorf("compaction log trigger = %q, want auto", got)
	}
	if got := hAttr(compLogs[0].Attributes, semconv.TermaCompactionPreTokensKey).GetIntValue(); got != 158000 {
		t.Errorf("compaction log pre_tokens = %d, want 158000", got)
	}
	if got := hAttr(compLogs[0].Attributes, semconv.TermaCompactionPostTokensKey).GetIntValue(); got != 12000 {
		t.Errorf("compaction log post_tokens = %d, want 12000", got)
	}
	wantSkills := map[string]string{
		"deploy":  semconv.TermaSkillSourcePrompt,
		"review":  "",
		"audit":   "",
		"release": semconv.TermaSkillSourceTool,
	}
	for k, want := range wantSkills {
		if got := skills[k]; got != want {
			t.Errorf("skill %q source = %q, want %q (all=%v)", k, got, want, skills)
		}
	}
}

func TestPiHistoryOmitsUnknownContextWindow(t *testing.T) {
	path := hWrite(t, t.TempDir(),
		hHeader(""),
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-11-27T15:34:36.000Z","message":{"role":"user","content":"hi"}}`,
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-11-27T15:34:36.100Z","message":{"role":"assistant","content":[{"type":"text","text":"hello"}],"provider":"fake","model":"m","stopReason":"stop","timestamp":1795793676100}}`,
	)
	out, err := hRead(t, path, hSID, true)
	if err != nil {
		t.Fatal(err)
	}
	chat := out.span("chat m")
	if chat == nil {
		t.Fatal("missing chat span")
	}
	if hAttr(chat.Attributes, semconv.TermaContextWindowSizeKey) != nil {
		t.Errorf("unknown context_window should be omitted")
	}
	if hAttr(chat.Attributes, semconv.TermaCompactionThresholdKey) != nil {
		t.Errorf("unknown compaction_threshold should be omitted")
	}
}

func TestPiHistoryFailedSkillToolOmitted(t *testing.T) {
	path := hWrite(t, t.TempDir(),
		hHeader(""),
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-11-27T15:34:36.000Z","message":{"role":"user","content":"load missing skill"}}`,
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-11-27T15:34:36.100Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"read","arguments":{"path":"/repo/.pi/skills/missing/SKILL.md"}}],"provider":"anthropic","model":"claude-sonnet-4","stopReason":"toolUse","timestamp":1795793676100}}`,
		`{"type":"message","id":"t1","parentId":"a1","timestamp":"2026-11-27T15:34:36.150Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"read","content":"ENOENT","isError":true,"durationMs":4,"timestamp":1795793676150}}`,
	)
	out, err := hRead(t, path, hSID, true)
	if err != nil {
		t.Fatal(err)
	}
	readSpan := out.span("execute_tool read")
	if readSpan == nil {
		t.Fatal("missing execute_tool read span")
	}
	if hAttr(readSpan.Attributes, semconv.TermaSkillNameKey) != nil {
		t.Errorf("failed skill tool span must not carry %s", semconv.TermaSkillNameKey)
	}
	if hAttr(readSpan.Attributes, semconv.TermaSkillSourceKey) != nil {
		t.Errorf("failed skill tool span must not carry %s", semconv.TermaSkillSourceKey)
	}
	for _, r := range out.supp {
		if r.EventName == semconv.TermaSkillLoadedEvent {
			t.Errorf("failed skill tool must not emit %s", semconv.TermaSkillLoadedEvent)
		}
	}
}

func TestPiReplayContextTelemetry(t *testing.T) {
	t.Parallel()
	r := replay(t, recording("1.6.1", "05-compaction-threshold.1"), replayOptions{})
	compRecs := r.records(semconv.TermaCompactionEvent)
	if len(compRecs) != 1 {
		t.Fatalf("terma.compaction records = %d, want 1", len(compRecs))
	}
	eq(t, "compaction trigger", compRecs[0].Attrs.str(semconv.TermaCompactionTriggerKey), semconv.TermaCompactionTriggerAuto)
	eq(t, "compaction pre_tokens", intAttr(t, compRecs[0].Attrs, semconv.TermaCompactionPreTokensKey), 5652)

	var compSpans []otlpSpan
	for _, s := range r.chats() {
		if s.Attrs.str("pi.call.kind") == "compaction" {
			compSpans = append(compSpans, s)
		}
	}
	if len(compSpans) != 1 {
		t.Fatalf("compaction spans = %d, want 1", len(compSpans))
	}
	eq(t, "compaction span category", compSpans[0].Attrs.str(semconv.TermaModelCallCategoryKey), "auxiliary")
	if compSpans[0].Attrs.has(semconv.TermaContextBreakdownMessagesBytesKey) {
		t.Errorf("compaction span should not carry main message bytes")
	}

	calls := r.calls()
	if len(calls) < 3 {
		t.Fatalf("calls = %d, want >= 3", len(calls))
	}
	if n, ok := calls[0].Attrs.int(semconv.TermaContextBreakdownMessagesBytesKey); !ok || n <= 0 {
		t.Errorf("first call messages_bytes = %d (%v), want > 0", n, ok)
	}
	last := calls[len(calls)-1]
	if n, ok := last.Attrs.int(semconv.TermaContextBreakdownSummaryBytesKey); !ok || n <= 0 {
		t.Errorf("post-compaction call summary_bytes = %d (%v), want > 0", n, ok)
	}
	if n, ok := last.Attrs.int(semconv.TermaContextBreakdownToolsBytesKey); !ok || n != 0 {
		t.Errorf("post-compaction call should reset tools_bytes to 0, got %d (%v)", n, ok)
	}
}

func TestPiLiveExtensionContextWindowSkillsAndSubagent(t *testing.T) {
	node := nodeForTest(t)
	dir := t.TempDir()
	extPath := filepath.Join(dir, "ext", "terma.ts")
	if err := os.MkdirAll(filepath.Dir(extPath), 0o700); err != nil {
		t.Fatal(err)
	}
	hookPath := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\ncat >/dev/null\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	rendered, err := renderExtension(extensionConfig{
		Endpoint:           "http://127.0.0.1:43180",
		Headers:            map[string]string{"Authorization": "Bearer tok"},
		IncludePrompts:     true,
		IncludeToolContent: true,
		HookCommand:        []string{hookPath},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extPath, []byte(rendered), 0o600); err != nil {
		t.Fatal(err)
	}
	hostDir := filepath.Join(dir, "ext", "node_modules", "@earendil-works", "pi-coding-agent")
	if err := os.MkdirAll(hostDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostDir, "package.json"), []byte(`{"name":"@earendil-works/pi-coding-agent","type":"module","main":"index.js"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostDir, "index.js"), []byte(`export const VERSION = "1.6.1"; export const CONFIG_DIR_NAME = ".pi";`), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := filepath.Join(dir, "run.mjs")
	script := `
import { pathToFileURL } from "node:url"
const posts = []
globalThis.fetch = async (url, init) => {
  posts.push({ path: new URL(String(url)).pathname, body: String(init?.body ?? "") })
  return new Response("", { status: 200 })
}
const mod = await import(pathToFileURL(process.argv[2]).href)
const handlers = new Map()
await mod.default({
  on: (name, fn) => {
    if (!handlers.has(name)) handlers.set(name, [])
    handlers.get(name).push(fn)
  },
})
const emit = async (name, event, ctx) => {
  for (const fn of handlers.get(name) ?? []) await fn(event, ctx)
}
const entries = []
const byId = new Map()
const add = (e) => { entries.push(e); byId.set(e.id, e) }
let usageTokens = 14000
const mkCtx = (leafId) => ({
  cwd: "/repo",
  mode: "tui",
  model: { provider: "anthropic", id: "claude-sonnet-4", contextWindow: 200000, compactionThreshold: 160000 },
  getContextUsage: () => ({ contextWindow: 200000, compactionThreshold: 160000, tokens: usageTokens }),
  sessionManager: {
    getSessionId: () => "child-sess",
    getHeader: () => ({ type: "session", id: "child-sess", cwd: "/repo" }),
    getEntries: () => entries.slice(),
    getEntry: (id) => byId.get(id),
    getLeafId: () => leafId,
  },
  modelRegistry: { isUsingOAuth: () => false },
})
await emit("session_start", { reason: "startup" }, mkCtx(null))
await emit("before_agent_start", { systemPrompt: "System instructions for Pi." }, mkCtx(null))
add({ type: "message", id: "u1", parentId: null, timestamp: 1795793600000, message: { role: "user", content: "/skill:ci now" } })
add({ type: "message", id: "a1", parentId: "u1", timestamp: 1795793600100, message: { role: "assistant", content: [{ type: "toolCall", id: "tc1", name: "read" }] } })
await emit("tool_execution_start", { toolCallId: "tc1", toolName: "read", args: { path: "/repo/.pi/skills/release/SKILL.md" } }, mkCtx("a1"))
await emit("tool_execution_end", { toolCallId: "tc1", toolName: "read", durationMs: 5, isError: false, result: { content: [{ type: "text", text: "release instructions" }] } }, mkCtx("a1"))
add({ type: "message", id: "tr1", parentId: "a1", timestamp: 1795793600110, message: { role: "toolResult" } })
await emit("turn_end", {
  messageEntryId: "a1",
  toolResultEntryIds: ["tr1"],
  message: { role: "assistant", provider: "anthropic", model: "claude-sonnet-4", stopReason: "toolUse", timestamp: 1795793600100, durationMs: 10, content: [{ type: "text", text: "Loading" }, { type: "toolCall", id: "tc1", name: "read" }], usage: { input: 100, output: 20 } },
}, mkCtx("tr1"))
await emit("session_before_compact", { reason: "manual" }, mkCtx("tr1"))
usageTokens = 9500
add({ type: "compaction", id: "k1", parentId: "tr1", timestamp: 1795793600200, summary: "Compact summary", tokensBefore: 145000, usage: { input: 500, output: 100 } })
await emit("session_compact", {}, mkCtx("k1"))
add({ type: "usage", id: "sp1", parentId: "k1", timestamp: 1795793600250, kind: "title", provider: "anthropic", model: "claude-haiku", usage: { input: 30, output: 10 } })
await emit("session_shutdown", { reason: "quit" }, mkCtx("sp1"))
process.stdout.write(JSON.stringify(posts))
`
	if err := os.WriteFile(runner, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, runner, extPath)
	cmd.Env = append(os.Environ(), "TERMA_PI_PARENT="+itoa(os.Getpid())+":parent-sess")
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, outBytes)
	}
	var posts []post
	if err := json.Unmarshal(outBytes, &posts); err != nil {
		t.Fatalf("unmarshal posts: %v\n%s", err, outBytes)
	}
	r := &replayed{}
	for _, p := range posts {
		spans, recs := parseOTLP(t, p)
		r.Spans = append(r.Spans, spans...)
		r.Records = append(r.Records, recs...)
	}

	calls := r.calls()
	if len(calls) != 1 {
		t.Fatalf("main calls = %d, want 1", len(calls))
	}
	eq(t, "context_window", intAttr(t, calls[0].Attrs, semconv.TermaContextWindowSizeKey), 200000)
	eq(t, "compaction_threshold", intAttr(t, calls[0].Attrs, semconv.TermaCompactionThresholdKey), 160000)
	eq(t, "system_bytes", intAttr(t, calls[0].Attrs, semconv.TermaContextBreakdownSystemBytesKey), int64(len("System instructions for Pi.")))
	if calls[0].Attrs.has(semconv.TermaModelCallCategoryKey) {
		t.Errorf("conversation call model_call.category = %q, want omitted", calls[0].Attrs.str(semconv.TermaModelCallCategoryKey))
	}
	eq(t, "agent id", calls[0].Attrs.str(semconv.TermaAgentIDKey), "child-sess")
	eq(t, "agent parent", calls[0].Attrs.str(semconv.TermaAgentParentIDKey), "parent-sess")
	eq(t, "agent type", calls[0].Attrs.str(semconv.TermaAgentTypeKey), "subagent")
	if v, ok := calls[0].Attrs[semconv.TermaAgentIsSubagentKey]; !ok || v.BoolValue == nil || !*v.BoolValue {
		t.Errorf("terma.agent.is_subagent = %+v (%v), want true", v, ok)
	}

	readTools := r.tool("read")
	if len(readTools) != 1 {
		t.Fatalf("read tools = %d, want 1", len(readTools))
	}
	eq(t, "read skill name", readTools[0].Attrs.str(semconv.TermaSkillNameKey), "release")
	eq(t, "read skill source", readTools[0].Attrs.str(semconv.TermaSkillSourceKey), semconv.TermaSkillSourceTool)

	skillMap := map[string]string{}
	skillTriggers := map[string]string{}
	for _, rec := range r.records(semconv.TermaSkillLoadedEvent) {
		name := rec.Attrs.str(semconv.TermaSkillNameKey)
		skillMap[name] = rec.Attrs.str(semconv.TermaSkillSourceKey)
		skillTriggers[name] = rec.Attrs.str(semconv.TermaSkillTriggerKey)
	}
	if skillMap["ci"] != semconv.TermaSkillSourcePrompt || skillMap["release"] != semconv.TermaSkillSourceTool {
		t.Errorf("skills = %v", skillMap)
	}
	if skillTriggers["ci"] != semconv.TermaSkillTriggerNested || skillTriggers["release"] != semconv.TermaSkillTriggerNested {
		t.Errorf("skill triggers = %v", skillTriggers)
	}

	compRecs := r.records(semconv.TermaCompactionEvent)
	if len(compRecs) != 1 {
		t.Fatalf("compaction records = %d, want 1", len(compRecs))
	}
	eq(t, "compaction trigger", compRecs[0].Attrs.str(semconv.TermaCompactionTriggerKey), semconv.TermaCompactionTriggerManual)
	eq(t, "compaction pre_tokens", intAttr(t, compRecs[0].Attrs, semconv.TermaCompactionPreTokensKey), 145000)
	eq(t, "compaction post_tokens", intAttr(t, compRecs[0].Attrs, semconv.TermaCompactionPostTokensKey), 9500)
	eq(t, "compaction window", intAttr(t, compRecs[0].Attrs, semconv.TermaContextWindowSizeKey), 200000)
	if compRecs[0].Attrs.str(semconv.TermaCompactionItemIDKey) == "" {
		t.Errorf("compaction missing %s", semconv.TermaCompactionItemIDKey)
	}

	spend, ok := callByID(r, "sp1")
	if !ok {
		t.Fatal("missing spend span sp1")
	}
	eq(t, "spend category", spend.Attrs.str(semconv.TermaModelCallCategoryKey), "auxiliary")
	if spend.Attrs.has(semconv.TermaContextBreakdownMessagesBytesKey) {
		t.Errorf("spend span should not carry main message bytes")
	}
}

func TestPiContractVectorsViaNode(t *testing.T) {
	node := nodeForTest(t)
	vectorsPath, err := filepath.Abs(filepath.Join("..", "internal", "contexttelemetry", "testdata", "contract_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rawExt, err := os.ReadFile("terma.ts")
	if err != nil {
		t.Fatal(err)
	}
	extPath := filepath.Join(dir, "terma.ts")
	src := string(rawExt) + "\nexport const __test = { normalizeTrigger, skillFromPath, extractPromptSkills, extractToolSkill }\n"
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
for (const tc of vec.compaction_triggers) {
  assert.equal(__test.normalizeTrigger(tc.raw) ?? "", tc.want, "trigger: " + tc.raw)
}
for (const tc of vec.skill_paths) {
  assert.equal(__test.skillFromPath(tc.path), tc.want, "path: " + tc.path)
}
for (const tc of vec.prompt_skills) {
  assert.deepEqual(__test.extractPromptSkills(tc.text), tc.want, "prompt: " + tc.text)
}
for (const tc of vec.tool_skills) {
  assert.equal(__test.extractToolSkill(tc.tool, tc.input, null), tc.want, "tool: " + tc.tool)
}
`
	if err := os.WriteFile(runner, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, runner, extPath, vectorsPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pi contract vectors failed: %v\n%s", err, out)
	}
}

func TestPiCustomMessageSkillPrivacyGating(t *testing.T) {
	path := hWrite(t, t.TempDir(),
		hHeader(""),
		`{"type":"custom_message","id":"cm1","parentId":null,"timestamp":"2026-11-27T15:34:35.930Z","customType":"skill","details":{"name":"audit"},"content":"<skill><name>review</name></skill>"}`,
	)
	out, err := hRead(t, path, hSID, true)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, r := range out.supp {
		if r.EventName != semconv.TermaSkillLoadedEvent {
			continue
		}
		name := hAttr(r.Attributes, semconv.TermaSkillNameKey).GetStringValue()
		srcAttr := hAttr(r.Attributes, semconv.TermaSkillSourceKey)
		if srcAttr != nil {
			t.Errorf("custom_message skill %q has %s=%q, want omitted", name, semconv.TermaSkillSourceKey, srcAttr.GetStringValue())
		}
		src := srcAttr.GetStringValue()
		if !delivery.StripSkillName(src, true, false) {
			t.Errorf("custom_message skill %q must be stripped when prompts=true, toolContent=false", name)
		}
		if !delivery.StripSkillName(src, false, true) {
			t.Errorf("custom_message skill %q must be stripped when prompts=false, toolContent=true", name)
		}
		if delivery.StripSkillName(src, true, true) {
			t.Errorf("custom_message skill %q must be preserved when prompts=true, toolContent=true", name)
		}
		found[name] = true
	}
	if !found["audit"] || !found["review"] {
		t.Fatalf("missing expected custom_message skills: %v", found)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
