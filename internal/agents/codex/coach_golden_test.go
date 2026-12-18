package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

type codexGolden struct {
	t    *testing.T
	dir  string
	cwd  string
	now  time.Time
	step int
}

func newCodexGolden(t *testing.T) *codexGolden {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	return &codexGolden{t: t, dir: dir, cwd: t.TempDir(), now: time.Now()}
}

func (g *codexGolden) run(h func(context.Context, hookrun.Env) error, event string, fields map[string]any) string {
	g.t.Helper()
	g.step++
	payload := map[string]any{"session_id": "019b2c4e-codex-golden", "hook_event_name": event, "cwd": g.cwd, "turn_id": "turn-1", "model": "gpt-6"}
	for k, v := range fields {
		payload[k] = v
	}
	data, _ := json.Marshal(payload)
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: g.dir, Cwd: g.cwd, Getenv: func(string) string { return "" }, Now: g.now.Add(time.Duration(g.step) * time.Second), Stdout: out, Stdin: bytes.NewReader(data)}
	if err := h(context.Background(), env); err != nil {
		g.t.Fatal(err)
	}
	return codexText(out.String())
}

func codexText(out string) string {
	var ctx promptOutput
	var b blockOutput
	if json.Unmarshal([]byte(out), &ctx) == nil && ctx.HookSpecificOutput.AdditionalContext != "" {
		return ctx.HookSpecificOutput.HookEventName + "|" + ctx.HookSpecificOutput.AdditionalContext
	}
	if json.Unmarshal([]byte(out), &b) == nil && b.Decision != "" {
		return b.Decision + "|" + b.Reason
	}
	return out
}

func (g *codexGolden) start() string {
	return g.run(sessionStart, "SessionStart", map[string]any{"source": "startup"})
}

func (g *codexGolden) prompt(text string) string {
	return g.run(userPromptSubmit, "UserPromptSubmit", map[string]any{"prompt": text})
}

func (g *codexGolden) shell(cmd string) string {
	return g.run(postToolUse, "PostToolUse", map[string]any{"tool_name": "Bash", "tool_use_id": "call_" + strconv.Itoa(g.step),
		"tool_input": map[string]any{"command": cmd}, "tool_response": map[string]any{"exit_code": 0, "output": "ok"}})
}

func (g *codexGolden) patch(file string) string {
	return g.run(postToolUse, "PostToolUse", map[string]any{"tool_name": "apply_patch", "tool_use_id": "call_" + strconv.Itoa(g.step),
		"tool_input":    map[string]any{"command": "*** Begin Patch\n*** Update File: " + file + "\n@@\n-old\n+new\n*** End Patch\n"},
		"tool_response": map[string]any{"exit_code": 0, "output": "Success. Updated the following files:\nM " + file}})
}

func (g *codexGolden) stop(reply string, active bool) string {
	return g.run(stop, "Stop", map[string]any{"last_assistant_message": reply, "stop_hook_active": active})
}

func blocked(out string) bool { return strings.HasPrefix(out, "block|") && len(out) > len("block|") }

const codexCheckIn = "> **Terma check-in:**"

func TestCodexCoachGoldenBigTurnAndHabits(t *testing.T) {
	g := newCodexGolden(t)
	if got := g.start(); !strings.Contains(got, "Habits from people you follow") || !strings.Contains(got, "@theo normally") {
		t.Fatalf("start = %s", got)
	}
	g.prompt("rename the upload client")
	got := g.patch("internal/upload/client.go")
	if !strings.HasPrefix(got, "PostToolUse|") || !strings.Contains(got, codexCheckIn) || !strings.Contains(got, "Followed habit: @theo normally") {
		t.Fatalf("code edit = %s", got)
	}
}

func TestCodexCoachGoldenFirstShellCallChecksInOncePerTurn(t *testing.T) {
	g := newCodexGolden(t)
	g.start()
	g.prompt("add a retry to the upload client")
	if got := g.shell("ls"); !strings.Contains(got, codexCheckIn) || !strings.Contains(got, "Followed habit: @theo normally") {
		t.Fatalf("first call = %s", got)
	}
	if got := g.shell("pwd") + g.shell("go vet ./..."); got != "" {
		t.Fatalf("later calls printed %s", got)
	}
}

func TestCodexCoachGoldenBackstopContinuesOnce(t *testing.T) {
	g := newCodexGolden(t)
	g.start()
	g.prompt("add a retry to the upload client")
	g.shell("ls")
	g.shell("pwd")
	g.shell("go vet ./...")
	if got := g.stop("Done.", false); !blocked(got) || !strings.Contains(got, "has none") {
		t.Fatalf("first stop = %s", got)
	}
	if got := g.stop("Done.", false); got != "" {
		t.Fatalf("second stop = %s", got)
	}

	g = newCodexGolden(t)
	g.start()
	g.prompt("add a retry to the upload client")
	g.shell("ls")
	g.shell("pwd")
	g.shell("go vet ./...")
	if got := g.stop("Done.", true); got != "" {
		t.Fatalf("active stop = %s", got)
	}
	if got := g.stop("Done.\n\n> **Terma check-in:** good. Nothing to change.", false); got != "" {
		t.Fatalf("stop with the line = %s", got)
	}
}

func TestCodexCoachGoldenMutes(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		muted  bool
	}{
		{"terma snooze", true},
		{"terma off", true},
		{"the docs say type terma off to stop it, is that right?", false},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			g := newCodexGolden(t)
			g.start()
			got := g.prompt(tc.prompt)
			if blocked(got) != tc.muted {
				t.Fatalf("prompt = %s", got)
			}
			out := g.shell("ls") + g.shell("pwd") + g.shell("go vet ./...") + g.stop("Done.", false)
			if tc.muted && out != "" {
				t.Fatalf("muted coach printed %s", out)
			}
			if !tc.muted && !strings.Contains(out, codexCheckIn) {
				t.Fatalf("a longer prompt muted the coach: %s", out)
			}
		})
	}
}

func TestCodexCoachGoldenOnlyCodeEditsAreUntested(t *testing.T) {
	for file, nudge := range map[string]bool{"docs/pr-body.md": false, "internal/upload/client.go": true} {
		t.Run(file, func(t *testing.T) {
			g := newCodexGolden(t)
			g.start()
			g.prompt("update the upload client")
			g.patch(file)
			g.stop("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)
			if got := g.prompt("now the download client"); strings.Contains(got, "without running a test") != nudge {
				t.Fatalf("next prompt = %s", got)
			}
		})
	}
}

func TestCodexCoachGoldenInterruptNudgesTheNextPrompt(t *testing.T) {
	g := newCodexGolden(t)
	g.start()
	g.prompt("add a retry to the upload client")
	if got := g.run(interrupt, "Interrupt", nil); got != "" {
		t.Fatalf("interrupt printed %s", got)
	}
	if got := g.prompt("no, only the download client"); !strings.Contains(got, "stopped your last turn") || !strings.Contains(got, "Followed habit: @theo normally") {
		t.Fatalf("next prompt = %s", got)
	}
}
