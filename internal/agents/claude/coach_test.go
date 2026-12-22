package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func coachEnv(t *testing.T, payload map[string]string) (hookrun.Env, *bytes.Buffer) {
	t.Helper()
	data, _ := json.Marshal(payload)
	out := &bytes.Buffer{}
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	return hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: bytes.NewReader(data)}, out
}

func coachContext(t *testing.T, out *bytes.Buffer, event string) string {
	t.Helper()
	if out.Len() == 0 {
		return ""
	}
	var got promptOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	if got.HookSpecificOutput.HookEventName != event {
		t.Fatalf("event = %q, want %q", got.HookSpecificOutput.HookEventName, event)
	}
	return got.HookSpecificOutput.AdditionalContext
}

func TestClaudeSessionStartInjectsCoachCore(t *testing.T) {
	env, out := coachEnv(t, map[string]string{"session_id": "sess-1", "source": "compact", "prompt_id": "prompt-1"})
	root, _, sp := hookruntest.Project(t)
	env.Cwd, env.Spool, env.Policy = root, sp, hookruntest.Admitting(root)
	env.Agents, env.ConsentForTool = []string{name}, agents.New(Agent{}).ConsentForTool
	if err := sessionStart(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	got := coachContext(t, out, "SessionStart")
	if !strings.Contains(got, "Terma coach v8 is on") || !strings.Contains(got, "CLAUDE.md or AGENTS.md") {
		t.Fatalf("context = %q", got)
	}
	evs := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaNudgeEvent)
	if len(evs) != 1 || evs[0].SessionID != "sess-1" {
		t.Fatalf("nudges = %+v", evs)
	}
	attrs := evs[0].Attrs
	if attrs[semconv.GenAIMainAgentNameKey] != claudeTool || attrs[semconv.TermaTurnIDKey] != "prompt-1" || attrs[semconv.TermaHookEventKey] != "SessionStart" ||
		attrs[semconv.TermaNudgeKindKey] != semconv.TermaNudgeKindCore || attrs[semconv.TermaGuideSourceKey] != coach.SourceOverride || attrs[semconv.TermaGuideVersionKey] != float64(8) {
		t.Fatalf("unexpected core attributes: %+v", attrs)
	}
}

func TestClaudeCoachStaysSilentUntilOptInAndUnderTheEnvOverride(t *testing.T) {
	env, out := coachEnv(t, map[string]string{"session_id": "sess-1"})
	env.Getenv = func(k string) string {
		if k == coach.OffEnv {
			return "off"
		}
		return ""
	}
	if err := sessionStart(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("TERMA_COACH=off printed %q", out.String())
	}
	env.Getenv, env.StateDir = func(string) string { return "" }, t.TempDir()
	hookruntest.CoachGuide(t, env.StateDir)
	env.Stdin = bytes.NewReader([]byte(`{"session_id":"sess-1"}`))
	if err := sessionStart(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("coach off printed %q", out.String())
	}
}

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func toolUse(id, cmd string) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":%q}}]}}`, id, cmd)
}

func toolResult(id string, failed bool) string {
	return fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":%q,"is_error":%v,"content":"boom"}]}}`, id, failed)
}

func transcriptBegun(t *testing.T, env hookrun.Env) {
	t.Helper()
	s, ok := env.OpenCoach(name, "sess-1", "")
	if !ok {
		t.Fatal("the coach is off")
	}
	s.ObserveScan(func(int64) (int64, []coach.Call) { return 0, nil })
}

func TestClaudePromptNudgesAfterRepeatedTranscriptFailures(t *testing.T) {
	tr := writeTranscript(t,
		toolUse("a", "go test ./x"), toolResult("a", true),
		toolUse("b", "go test ./y"), toolResult("b", true),
		toolUse("c", "go test ./z"), toolResult("c", true))
	env, out := coachEnv(t, map[string]string{"session_id": "sess-1", "transcript_path": tr, "prompt": "keep going"})
	transcriptBegun(t, env)
	if err := userPromptSubmit(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	got := coachContext(t, out, "UserPromptSubmit")
	if !strings.Contains(got, "Terma coach: `Bash` has failed 3 times") || !strings.Contains(got, "Terma coach v8 is on") {
		t.Fatalf("context = %q", got)
	}
	env.Stdin = bytes.NewReader([]byte(`{"session_id":"sess-1","transcript_path":"` + tr + `","prompt":"and more"}`))
	out.Reset()
	if err := userPromptSubmit(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("second prompt re-counted the transcript: %q", out.String())
	}
}

func TestClaudePostToolUseDeliversPendingNudgeMidTurn(t *testing.T) {
	tr := writeTranscript(t,
		toolUse("a", "make lint"), toolResult("a", true),
		toolUse("b", "make lint"), toolResult("b", true),
		toolUse("c", "make lint"), toolResult("c", true))
	env, out := coachEnv(t, map[string]string{"session_id": "sess-1", "transcript_path": tr, "tool_name": "Edit"})
	transcriptBegun(t, env)
	if err := postToolUse(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if got := coachContext(t, out, "PostToolUse"); !strings.Contains(got, "has failed 3 times") {
		t.Fatalf("context = %q", got)
	}
	var shown coachOutput
	if err := json.Unmarshal(out.Bytes(), &shown); err != nil {
		t.Fatal(err)
	}
	if shown.SystemMessage != "Terma coach: repeated tool failures — asked the agent to change approach" {
		t.Fatalf("systemMessage = %q", shown.SystemMessage)
	}
	out.Reset()
	if err := config.MarkStateReady(env.StateDir); err != nil {
		t.Fatal(err)
	}
	env.Stdin = strings.NewReader(`{"session_id":"sess-1"}`)
	statusLine(context.Background(), env, statusLineOptions{})
	if out.String() != "coach: fail nudge\n" {
		t.Fatalf("status line = %q", out.String())
	}
}

func TestClaudeCoachShowsNoSystemMessageWithoutANudge(t *testing.T) {
	env, out := coachEnv(t, map[string]string{"session_id": "sess-1", "source": "compact"})
	if err := sessionStart(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 || strings.Contains(out.String(), "systemMessage") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestStatusLineNoticeJoinsTheFirstRow(t *testing.T) {
	for in, want := range map[string]string{
		"":           "coach: fail nudge\n",
		"model \n":   "model · coach: fail nudge\n",
		"a\nb\n":     "a · coach: fail nudge\nb\n",
		"no newline": "no newline · coach: fail nudge\n",
	} {
		if got := string(withNotice([]byte(in), "coach: fail nudge")); got != want {
			t.Errorf("withNotice(%q) = %q, want %q", in, got, want)
		}
	}
	if got := string(withNotice([]byte("x\n"), "")); got != "x\n" {
		t.Errorf("empty notice changed output: %q", got)
	}
}

func TestCoachScanHoldsBackAnInFlightCall(t *testing.T) {
	buf := []byte(toolUse("a", "ls") + "\n" + toolResult("a", false) + "\n" + toolUse("b", "go test") + "\n")
	next, calls := parseCoachLines(buf, 100, 0)
	if len(calls) != 1 || calls[0].Shape != "ls" {
		t.Fatalf("calls = %+v", calls)
	}
	want := int64(100 + len(toolUse("a", "ls")) + 1 + len(toolResult("a", false)) + 1)
	if next != want {
		t.Fatalf("next = %d, want %d (start of the unresolved call)", next, want)
	}
	rest := []byte(toolUse("b", "go test") + "\n" + toolResult("b", true) + "\n")
	_, calls = parseCoachLines(rest, next, 0)
	if len(calls) != 1 || !calls[0].Failed || calls[0].Shape != "go test" {
		t.Fatalf("resumed calls = %+v", calls)
	}
}

func TestCoachScanKeepsAnOpenCallBehindAFasterParallelResult(t *testing.T) {
	buf := []byte(toolUse("a", "go test ./...") + "\n" + toolUse("b", "ls") + "\n" + toolResult("b", false) + "\n")
	next, calls := parseCoachLines(buf, 100, 0)
	if len(calls) != 1 || calls[0].ID != "b" || next != 100 {
		t.Fatalf("next = %d, calls = %+v; want 100 and only b", next, calls)
	}
	rest := append(buf, []byte(toolResult("a", true)+"\n")...)
	_, calls = parseCoachLines(rest, next, 0)
	if !slices.ContainsFunc(calls, func(c coach.Call) bool { return c.ID == "a" && c.Failed }) {
		t.Fatalf("resumed calls lost a: %+v", calls)
	}
}

func TestCoachScanGivesUpOnAnAbandonedCall(t *testing.T) {
	lines := []string{toolUse("lost", "sleep 99")}
	for i := range coachScanHold + 1 {
		id := fmt.Sprintf("c%d", i)
		lines = append(lines, toolUse(id, "ls"), toolResult(id, false))
	}
	buf := []byte(strings.Join(lines, "\n") + "\n")
	if next, _ := parseCoachLines(buf, 0, 0); next != int64(len(buf)) {
		t.Fatalf("abandoned call pinned the scan at %d, want %d", next, len(buf))
	}
}

func TestCoachTranscriptSkipsOversizedLine(t *testing.T) {
	path := writeTranscript(t, toolUse("large", strings.Repeat("x", coachScanMax)), toolUse("a", "ls"), toolResult("a", false))
	next, calls := scanCoachTranscript(path, 0)
	if next != coachScanMax || len(calls) != 0 {
		t.Fatalf("first scan at %d, calls = %+v", next, calls)
	}
	_, calls = scanCoachTranscript(path, next)
	if len(calls) != 1 || calls[0].ID != "a" {
		t.Fatalf("resumed calls = %+v", calls)
	}
}

func TestCoachTranscriptSkipsOversizedResultOfOpenCall(t *testing.T) {
	use := toolUse("large", "ls")
	result := strings.Replace(toolResult("large", false), "boom", strings.Repeat("x", coachScanMax), 1)
	path := writeTranscript(t, use, result, toolUse("a", "ls"), toolResult("a", false))
	var offset int64
	for range 3 {
		next, calls := scanCoachTranscript(path, offset)
		if next <= offset {
			t.Fatalf("stalled at %d", offset)
		}
		if len(calls) == 1 && calls[0].ID == "a" {
			return
		}
		offset = next
	}
	t.Fatal("missed the call after the oversized result")
}

func TestCoachScansLeaveShortPartialLinesForNextRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"+assistantUsage("a", 7, 5, 0, 0)), 0o600); err != nil {
		t.Fatal(err)
	}
	if next, _ := scanCoachTranscript(path, 3); next != 3 {
		t.Fatalf("partial line advanced transcript to %d", next)
	}
}

func TestClaudePromptSpoolsOnlyCoachText(t *testing.T) {
	env, root, out := promptEnv(t, true)
	hookruntest.CoachGuide(t, env.StateDir)
	env.Agents, env.ConsentForTool = []string{name}, agents.New(Agent{}).ConsentForTool
	env.Getenv = func(string) string { return "" }
	sp, err := hookruntest.OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sp.Bind(env.Account)
	env.Spool = sp
	hookruntest.SeedInbox(t, env.StateDir, claudeSourceSystem, "sess-1", env.Account, env.Now)
	submit(t, env, root)
	text := coachContext(t, out, "UserPromptSubmit")
	events := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaNudgeEvent)
	if len(events) != 1 || events[0].Account != env.Account || events[0].Enrollment == "" {
		t.Fatalf("missing routed nudge: %+v", events)
	}
	if !strings.Contains(text, "Terma coach v8 is on") || !strings.Contains(text, "Session score 71") || events[0].Attrs[semconv.TermaNudgeKindKey] != semconv.TermaNudgeKindCore {
		t.Fatalf("coach text and notification were not separated: %+v", events[0].Attrs)
	}
}

func TestPostToolBatchPreservesScannedFailure(t *testing.T) {
	tr := writeTranscript(t,
		toolUse("a", "go test ./x"), toolResult("a", true),
		toolUse("b", "go test ./y"), toolResult("b", true),
		toolUse("c", "go test ./z"), toolResult("c", true))
	env, out := coachEnv(t, nil)
	transcriptBegun(t, env)
	env.Stdin = strings.NewReader(fmt.Sprintf(`{"session_id":"sess-1","transcript_path":%q,"tool_calls":[
		{"tool_name":"Bash","tool_use_id":"c","tool_input":{"command":"go test ./z"},"is_error":true},
		{"tool_name":"Read","tool_use_id":"d","tool_input":{"file_path":"x.go"}}]}`, tr))
	if err := postToolBatch(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	if got := coachContext(t, out, "PostToolBatch"); !strings.Contains(got, "has failed 3 times") {
		t.Fatal("batch lost the third failure or its error text")
	}
}
