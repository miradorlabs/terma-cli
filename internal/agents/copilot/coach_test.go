package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func copilotCoachRun(t *testing.T, dir string, h func(context.Context, hookrun.Env) error, payload string) string {
	t.Helper()
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
	if err := h(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return ""
	}
	var got promptOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	return got.AdditionalContext
}

const copilotCore = "Terma coach v10 is observing"

func TestCopilotCoachDeliversTheCoreOnceAtSessionStart(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := copilotCoachRun(t, dir, sessionStart, `{"session_id":"p1"}`); !strings.HasPrefix(got, copilotCore) || !strings.Contains(got, "copilot-instructions.md") {
		t.Fatalf("start = %q", got)
	}
	got := copilotCoachRun(t, dir, prompt, `{"session_id":"p1","prompt":"fix the build"}`)
	got += copilotCoachRun(t, dir, postToolUse, `{"session_id":"p1","tool_name":"bash","tool_input":{"command":"ls"},"tool_result":{"result_type":"success"}}`)
	got += copilotCoachRun(t, dir, stop, `{"session_id":"p1"}`)
	if got != "" {
		t.Fatalf("later hooks printed %q", got)
	}
}

func TestCopilotCoachTakesTheCoreAtTheFirstPromptWithoutAStart(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := copilotCoachRun(t, dir, prompt, `{"session_id":"p1","prompt":"fix the build"}`); !strings.HasPrefix(got, copilotCore) {
		t.Fatalf("first prompt = %q", got)
	}
	if got := copilotCoachRun(t, dir, prompt, `{"session_id":"p1","prompt":"and the tests"}`); got != "" {
		t.Fatalf("second prompt = %q", got)
	}
}

func TestCopilotCoachRedeliversTheCoreAtEverySessionStart(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	copilotCoachRun(t, dir, sessionStart, `{"session_id":"p1"}`)
	if got := copilotCoachRun(t, dir, sessionStart, `{"session_id":"p1"}`); !strings.HasPrefix(got, copilotCore) {
		t.Fatalf("resumed start = %q", got)
	}
}

func TestCopilotCoachOffDeliversNothing(t *testing.T) {
	dir := t.TempDir()
	got := copilotCoachRun(t, dir, sessionStart, `{"session_id":"p1"}`)
	got += copilotCoachRun(t, dir, prompt, `{"session_id":"p1","prompt":"fix the build"}`)
	if got != "" {
		t.Fatalf("coach off printed %q", got)
	}
}

func copilotSkillGuide(t *testing.T, deliver bool) []any {
	t.Helper()
	root, stateDir, sp := hookruntest.Project(t)
	hookruntest.CoachOn(t, stateDir)
	env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Cwd: root, Policy: hookruntest.Admitting(root), Spool: sp, Version: "test", Getenv: func(string) string { return "" }}
	if deliver {
		out := &bytes.Buffer{}
		start := env
		start.Stdout, start.Stdin = out, strings.NewReader(payload("SessionStart", root, ""))
		if err := sessionStart(context.Background(), start); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), copilotCore) {
			t.Fatalf("start = %q", out.String())
		}
	}
	env.Stdin = strings.NewReader(payload("PostToolUse", root, `"tool_name":"view_file","tool_input":{"path":"`+hookruntest.InJSON(filepath.Join(root, ".agents", "skills", "release", "SKILL.md"))+`"},"tool_result":{"result_type":"success"}`))
	if err := postToolUse(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	evs := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaSkillLoadedEvent)
	if len(evs) != 1 {
		t.Fatalf("skill events = %+v", evs)
	}
	return []any{evs[0].Attrs[semconv.TermaGuideIDKey], evs[0].Attrs[semconv.TermaGuideVersionKey], evs[0].Attrs[semconv.TermaGuideSourceKey]}
}

func TestCopilotHookRecordsCarryTheDeliveredGuide(t *testing.T) {
	if got := copilotSkillGuide(t, true); got[0] != "default" || got[1] != float64(10) || got[2] != "override" {
		t.Fatalf("skill guide = %v", got)
	}
}

func TestCopilotHookRecordsWithoutADeliveryCarryNoGuide(t *testing.T) {
	if got := copilotSkillGuide(t, false); got[0] != nil || got[1] != nil || got[2] != nil {
		t.Fatalf("undelivered skill guide = %v", got)
	}
}

func TestCopilotGuideReachesAnOpenSession(t *testing.T) {
	for name, handler := range map[string]func(context.Context, hookrun.Env) error{"prompt": prompt, "tool result": postToolUse} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			hookruntest.GuideReachesAnOpenSession(t, dir,
				func() string {
					return copilotCoachRun(t, dir, handler, `{"session_id":"p1","prompt":"go on","tool_name":"bash"}`)
				},
				func() string {
					return copilotCoachRun(t, dir, handler, `{"session_id":"p1","agent_id":"a1","prompt":"go on","tool_name":"bash"}`)
				})
		})
	}
}
