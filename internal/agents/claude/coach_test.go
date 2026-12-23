package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const coachCore = "Terma coach v10 is observing"

func interactive(k string) string {
	if k == coach.HeadlessEnv {
		return "1"
	}
	return ""
}

func coachEnv(t *testing.T) (hookrun.Env, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	return hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: interactive, Now: time.Now(), Stdout: out}, out
}

func runCoachHook(t *testing.T, env hookrun.Env, handler func(context.Context, hookrun.Env) error, payload map[string]string) string {
	t.Helper()
	out := env.Stdout.(*bytes.Buffer)
	out.Reset()
	data, _ := json.Marshal(payload)
	env.Stdin = bytes.NewReader(data)
	if err := handler(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return ""
	}
	if strings.Contains(out.String(), "systemMessage") {
		t.Fatalf("printed a system message: %s", out)
	}
	var got promptOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	if want := payload["hook_event_name"]; got.HookSpecificOutput.HookEventName != want {
		t.Fatalf("event = %q, want %q", got.HookSpecificOutput.HookEventName, want)
	}
	return got.HookSpecificOutput.AdditionalContext
}

func sessionStartPayload(source string) map[string]string {
	return map[string]string{"session_id": "sess-1", "hook_event_name": "SessionStart", "source": source}
}

func promptPayload(prompt string) map[string]string {
	return map[string]string{"session_id": "sess-1", "hook_event_name": "UserPromptSubmit", "prompt": prompt}
}

func TestClaudeSessionStartDeliversAFullSizeServerGuideWhole(t *testing.T) {
	const claudeContextCap = 10_000
	env, out := coachEnv(t)
	if err := coach.ResetGuide(env.StateDir); err != nil {
		t.Fatal(err)
	}
	env.Account = hookruntest.Account
	core := "Save it in {{rules_file}}. v{{version}}. {{mute_hint}}"
	habits := "## Your habits\n\n- " + strings.Repeat("h", 2000)
	following := "- " + strings.Repeat("f", 2000)
	core += strings.Repeat("c", 9000-len(core)-len(habits)-len(following)-4)
	body := "<!-- terma-coach version: 12 -->\n<!-- terma-coach guide: default -->\n<!-- section: core -->\n" + core +
		"\n\n<!-- section: habits -->\n" + habits + "\n\n<!-- section: following -->\n" + following + "\n"
	if err := coach.Publish(env.StateDir, coach.Envelope{Account: env.Account, GuideID: coach.DefaultID, Version: 12, FormatMajor: coach.FormatMajor, Body: body}, nil); err != nil {
		t.Fatal(err)
	}
	if d := coach.Load(env.StateDir, env.Account); d.Source != coach.SourceServer || d.Version != 12 {
		t.Fatalf("loaded %s v%d", d.Source, d.Version)
	}
	filled := strings.NewReplacer("{{rules_file}}", coachProfile.RulesFile, "{{version}}", "12", "{{mute_hint}}", coach.MuteHint).Replace(core)
	want := filled + "\n\n" + habits + "\n\n" + following
	check := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: context is %d bytes, want the whole %d-byte guide", name, len(got), len(want))
		}
		if n := utf8.RuneCountInString(got); n >= claudeContextCap {
			t.Errorf("%s: context is %d characters, over Claude Code's cap", name, n)
		}
		t.Logf("%s: a 9000-byte guide makes %d characters of context and %d bytes of hook output", name, utf8.RuneCountInString(got), out.Len())
	}
	for _, source := range []string{"startup", "compact"} {
		check(source, runCoachHook(t, env, sessionStart, sessionStartPayload(source)), want)
	}
	body = strings.Replace(body, following, strings.ToUpper(following), 1)
	if err := coach.Publish(env.StateDir, coach.Envelope{Account: env.Account, GuideID: coach.DefaultID, Version: 12, FormatMajor: coach.FormatMajor, Body: body}, nil); err != nil {
		t.Fatal(err)
	}
	check("replacement", runCoachHook(t, env, postToolUse, toolPayload("Edit", "")),
		"This replaces the earlier Terma coach text in this session.\n\n"+strings.Replace(want, following, strings.ToUpper(following), 1))
}

func TestClaudeSessionStartDeliversTheCore(t *testing.T) {
	env, _ := coachEnv(t)
	env.Agents, env.ConsentForTool = []string{name}, agents.New(Agent{}).ConsentForTool
	got := runCoachHook(t, env, sessionStart, sessionStartPayload("startup"))
	if !strings.Contains(got, coachCore) || !strings.Contains(got, "CLAUDE.md or AGENTS.md") {
		t.Fatalf("context = %q", got)
	}
	if again := runCoachHook(t, env, userPromptSubmit, promptPayload("hi")); again != "" {
		t.Fatalf("the prompt after a delivered core resent it: %q", again)
	}
}

func TestClaudeCompactionRedeliversTheCore(t *testing.T) {
	env, _ := coachEnv(t)
	if got := runCoachHook(t, env, sessionStart, sessionStartPayload("startup")); !strings.Contains(got, coachCore) {
		t.Fatalf("startup context = %q", got)
	}
	if got := runCoachHook(t, env, sessionStart, sessionStartPayload("compact")); !strings.Contains(got, coachCore) {
		t.Fatalf("compact context = %q", got)
	}
	if got := runCoachHook(t, env, userPromptSubmit, promptPayload("hi")); got != "" {
		t.Fatalf("the prompt after compaction resent the core: %q", got)
	}
}

func TestClaudePromptDeliversTheCoreOnlyIfNotYetDelivered(t *testing.T) {
	env, _ := coachEnv(t)
	if got := runCoachHook(t, env, userPromptSubmit, promptPayload("hi")); !strings.Contains(got, coachCore) {
		t.Fatalf("first prompt context = %q", got)
	}
	for _, prompt := range []string{"hi", "again", "and again"} {
		if got := runCoachHook(t, env, userPromptSubmit, promptPayload(prompt)); got != "" {
			t.Fatalf("prompt %q resent the core: %q", prompt, got)
		}
	}
}

func TestClaudeHarnessTurnsDoNotTakeTheCore(t *testing.T) {
	env, _ := coachEnv(t)
	if got := runCoachHook(t, env, userPromptSubmit, promptPayload("<task-notification>\n<status>completed</status>\n</task-notification>")); got != "" {
		t.Fatalf("a harness turn took the core: %q", got)
	}
	if got := runCoachHook(t, env, userPromptSubmit, promptPayload("hi")); !strings.Contains(got, coachCore) {
		t.Fatalf("the person's turn missed the core: %q", got)
	}
}

func TestClaudeCoachOffDeliversNothing(t *testing.T) {
	env, _ := coachEnv(t)
	env.Getenv = func(k string) string {
		if k == coach.OffEnv {
			return "off"
		}
		return interactive(k)
	}
	if got := runCoachHook(t, env, sessionStart, sessionStartPayload("startup")); got != "" {
		t.Fatalf("TERMA_COACH=off delivered %q", got)
	}
	env.Getenv, env.StateDir = interactive, t.TempDir()
	hookruntest.CoachGuide(t, env.StateDir)
	if got := runCoachHook(t, env, sessionStart, sessionStartPayload("startup")); got != "" {
		t.Fatalf("coach not opted in delivered %q", got)
	}
	if got := runCoachHook(t, env, userPromptSubmit, promptPayload("hi")); got != "" {
		t.Fatalf("coach not opted in delivered %q on a prompt", got)
	}
}

func TestClaudeHeadlessRunDeliversNothing(t *testing.T) {
	env, _ := coachEnv(t)
	env.Getenv = func(k string) string {
		if k == "CLAUDE_CODE_ENTRYPOINT" {
			return "sdk-ts"
		}
		return ""
	}
	if got := runCoachHook(t, env, sessionStart, sessionStartPayload("startup")); got != "" {
		t.Fatalf("a headless start delivered %q", got)
	}
	if got := runCoachHook(t, env, userPromptSubmit, promptPayload("hi")); got != "" {
		t.Fatalf("a headless prompt delivered %q", got)
	}
}

func TestClaudeHookRecordsCarryTheDeliveredGuide(t *testing.T) {
	started := time.Date(2026, 10, 28, 3, 31, 0, 0, time.UTC)
	spooled := func(t *testing.T, coached bool) []spool.Event {
		t.Helper()
		env := titleEnv(t)
		if coached {
			hookruntest.CoachOnSince(t, env.StateDir, started)
		}
		env.Getenv, env.Stdout, env.Now = interactive, &bytes.Buffer{}, started
		env.ConsentForTool = agents.New(Agent{}).ConsentForTool
		path := transcript(t, t.TempDir(), assistantRecord("req_a", "2026-10-28T03:31:45Z", 76))
		runClaudeHook(t, env, sessionStart, map[string]any{"hook_event_name": "SessionStart", "source": "startup", "transcript_path": path})
		if delivered := strings.Contains(env.Stdout.(*bytes.Buffer).String(), coachCore); delivered != coached {
			t.Fatalf("core delivered = %v, want %v", delivered, coached)
		}
		stopClaude(t, env, path)
		var out []spool.Event
		for _, e := range hookruntest.Spooled(t, env.Spool) {
			if e.SessionID == titleSession {
				out = append(out, e)
			}
		}
		return out
	}
	events := spooled(t, true)
	for _, name := range []string{semconv.TermaSessionStartEvent, semconv.TermaModelCallResponseEvent} {
		if len(hookruntest.Named(events, name)) != 1 {
			t.Fatalf("%s was not spooled: %+v", name, events)
		}
	}
	for _, e := range events {
		if e.Attrs[semconv.TermaGuideIDKey] != "default" || e.Attrs[semconv.TermaGuideVersionKey] != float64(10) || e.Attrs[semconv.TermaGuideSourceKey] != coach.SourceOverride {
			t.Errorf("%s carries guide %v/%v/%v", e.Name, e.Attrs[semconv.TermaGuideIDKey], e.Attrs[semconv.TermaGuideVersionKey], e.Attrs[semconv.TermaGuideSourceKey])
		}
	}
	bare := spooled(t, false)
	if len(hookruntest.Named(bare, semconv.TermaModelCallResponseEvent)) != 1 {
		t.Fatalf("the uncoached turn's call response was not spooled: %+v", bare)
	}
	for _, e := range bare {
		for _, k := range []string{semconv.TermaGuideIDKey, semconv.TermaGuideVersionKey, semconv.TermaGuideSourceKey} {
			if _, ok := e.Attrs[k]; ok {
				t.Errorf("%s without a delivered guide carries %s", e.Name, k)
			}
		}
	}
}

func toolPayload(tool, agentID string) map[string]string {
	return map[string]string{"session_id": "sess-1", "hook_event_name": "PostToolUse", "tool_name": tool, "agent_id": agentID}
}

func TestClaudeGuideReachesAnOpenSession(t *testing.T) {
	for name, tc := range map[string]struct {
		handler func(context.Context, hookrun.Env) error
		payload map[string]string
	}{
		"prompt":      {userPromptSubmit, promptPayload("hi")},
		"edit result": {postToolUse, toolPayload("Edit", "")},
		"task result": {postToolUse, toolPayload("Task", "")},
	} {
		t.Run(name, func(t *testing.T) {
			env := hookrun.Env{StateDir: t.TempDir(), Cwd: t.TempDir(), Getenv: interactive, Stdout: &bytes.Buffer{}}
			hookruntest.GuideReachesAnOpenSession(t, env.StateDir,
				func() string { return runCoachHook(t, env, tc.handler, tc.payload) },
				func() string { return runCoachHook(t, env, postToolUse, toolPayload("Edit", "agent-1")) })
		})
	}
}

func TestClaudeConcurrentToolResultsDeliverAChangedGuideOnce(t *testing.T) {
	env, _ := coachEnv(t)
	runCoachHook(t, env, sessionStart, sessionStartPayload("startup"))
	hookruntest.WriteFile(t, env.Cwd, "coach.md", "<!-- terma-coach version: 10 -->\n<!-- section: core -->\nChanged.\n")
	if _, err := coach.UseGuide(env.StateDir, env.Cwd); err != nil {
		t.Fatal(err)
	}
	outs := make([]bytes.Buffer, 8)
	var wg sync.WaitGroup
	for i := range outs {
		wg.Go(func() {
			e := env
			e.Stdout, e.Stdin = &outs[i], strings.NewReader(`{"session_id":"sess-1","hook_event_name":"PostToolUse","tool_name":"Edit"}`)
			if err := postToolUse(context.Background(), e); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	delivered := 0
	for i := range outs {
		delivered += strings.Count(outs[i].String(), "Changed.")
	}
	if delivered != 1 {
		t.Fatalf("delivered %d times, want once", delivered)
	}
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestClaudeGuideThatCouldNotBeWrittenIsDeliveredNextTime(t *testing.T) {
	env, _ := coachEnv(t)
	broken := env
	broken.Stdout, broken.Stdin = brokenPipe{}, strings.NewReader(`{"session_id":"sess-1","hook_event_name":"PostToolUse","tool_name":"Edit"}`)
	if err := postToolUse(context.Background(), broken); err != nil {
		t.Fatal(err)
	}
	if got := runCoachHook(t, env, postToolUse, toolPayload("Edit", "")); !strings.HasPrefix(got, coachCore) {
		t.Fatalf("after a failed write = %q", got)
	}
}
