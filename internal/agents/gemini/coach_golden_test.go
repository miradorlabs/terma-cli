package gemini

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
)

type geminiGolden struct {
	t    *testing.T
	dir  string
	cwd  string
	now  time.Time
	step int
}

func newGeminiGolden(t *testing.T) *geminiGolden {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	return &geminiGolden{t: t, dir: dir, cwd: t.TempDir(), now: time.Now()}
}

func (g *geminiGolden) run(h func(context.Context, hookrun.Env) error, event string, fields map[string]any) string {
	g.t.Helper()
	g.step++
	payload := map[string]any{"session_id": "gemini-golden-1", "hook_event_name": event, "cwd": g.cwd,
		"transcript_path": filepath.Join(g.cwd, "chat.json"), "timestamp": g.now.Format(time.RFC3339)}
	for k, v := range fields {
		payload[k] = v
	}
	data, _ := json.Marshal(payload)
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: g.dir, Cwd: g.cwd, Getenv: func(string) string { return "" }, Now: g.now.Add(time.Duration(g.step) * time.Second), Stdout: out, Stdin: bytes.NewReader(data)}
	if err := h(context.Background(), env); err != nil {
		g.t.Fatal(err)
	}
	var ctx coachOutput
	var d decisionOutput
	switch {
	case json.Unmarshal(out.Bytes(), &ctx) == nil && ctx.HookSpecificOutput.AdditionalContext != "":
		return ctx.HookSpecificOutput.HookEventName + "|" + ctx.HookSpecificOutput.AdditionalContext
	case json.Unmarshal(out.Bytes(), &d) == nil && d.Decision != "":
		return d.Decision + "|" + d.Reason
	}
	return out.String()
}

func (g *geminiGolden) start() string {
	return g.run(sessionStart, "SessionStart", map[string]any{"source": "startup"})
}

func (g *geminiGolden) prompt(text string) string {
	return g.run(prompt, "BeforeAgent", map[string]any{"prompt": text})
}

func (g *geminiGolden) shell(cmd string) string {
	return g.run(afterTool, "AfterTool", map[string]any{"tool_name": "run_shell_command", "tool_input": map[string]any{"command": cmd, "description": "run it"},
		"tool_response": map[string]any{"llmContent": "Command: " + cmd + "\nExit Code: 0", "returnDisplay": "ok"}})
}

func (g *geminiGolden) write(name string) string {
	return g.run(afterTool, "AfterTool", map[string]any{"tool_name": "write_file", "tool_input": map[string]any{"file_path": filepath.Join(g.cwd, name), "content": "x"},
		"tool_response": map[string]any{"llmContent": "Successfully wrote", "returnDisplay": "ok"}})
}

func (g *geminiGolden) afterAgent(reply string, active bool) string {
	return g.run(afterAgent, "AfterAgent", map[string]any{"prompt": "the task", "prompt_response": reply, "stop_hook_active": active})
}

const geminiCheckIn = "> **Terma check-in:**"

func TestGeminiCoachGoldenBigTurnAndHabits(t *testing.T) {
	g := newGeminiGolden(t)
	if got := g.start(); !strings.Contains(got, "Habits from people you follow") || !strings.Contains(got, "@theo normally") {
		t.Fatalf("start = %s", got)
	}
	g.prompt("rename the upload client")
	if got := g.write("client.go"); !strings.HasPrefix(got, "AfterTool|") || !strings.Contains(got, geminiCheckIn) || !strings.Contains(got, "Followed habit: @theo normally") {
		t.Fatalf("code edit = %s", got)
	}
	g = newGeminiGolden(t)
	g.start()
	g.prompt("add a retry to the upload client")
	if got := g.shell("ls"); !strings.Contains(got, geminiCheckIn) || !strings.Contains(got, "Followed habit: @theo normally") {
		t.Fatalf("first call = %s", got)
	}
	if got := g.shell("pwd") + g.shell("go vet ./..."); got != "" {
		t.Fatalf("later calls printed %s", got)
	}
}

func TestGeminiCoachGoldenBackstopContinuesOnce(t *testing.T) {
	g := newGeminiGolden(t)
	g.start()
	g.prompt("add a retry to the upload client")
	g.shell("ls")
	g.shell("pwd")
	g.shell("go vet ./...")
	if got := g.afterAgent("Done.", false); !strings.HasPrefix(got, "block|") || !strings.Contains(got, "has none") {
		t.Fatalf("first after-agent = %s", got)
	}
	if got := g.afterAgent("Done.", false); got != "" {
		t.Fatalf("second after-agent = %s", got)
	}
	g = newGeminiGolden(t)
	g.start()
	g.prompt("add a retry to the upload client")
	g.shell("ls")
	g.shell("pwd")
	g.shell("go vet ./...")
	if got := g.afterAgent("Done.", true); got != "" {
		t.Fatalf("active after-agent = %s", got)
	}
	if got := g.afterAgent("Done.\n\n> **Terma check-in:** good. Nothing to change.", false); got != "" {
		t.Fatalf("after-agent with the line = %s", got)
	}
}

func TestGeminiCoachGoldenMutes(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		muted  bool
	}{
		{"terma snooze", true},
		{"terma off", true},
		{"the docs say type terma off to stop it, is that right?", false},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			g := newGeminiGolden(t)
			g.start()
			if got := g.prompt(tc.prompt); strings.HasPrefix(got, "deny|") != tc.muted {
				t.Fatalf("prompt = %s", got)
			}
			out := g.shell("ls") + g.shell("pwd") + g.shell("go vet ./...") + g.afterAgent("Done.", false)
			if tc.muted && out != "" {
				t.Fatalf("muted coach printed %s", out)
			}
			if !tc.muted && !strings.Contains(out, geminiCheckIn) {
				t.Fatalf("a longer prompt muted the coach: %s", out)
			}
		})
	}
}

func TestGeminiCoachGoldenOnlyCodeEditsAreUntested(t *testing.T) {
	for file, nudge := range map[string]bool{"pr-body.md": false, "client.go": true} {
		t.Run(file, func(t *testing.T) {
			g := newGeminiGolden(t)
			g.start()
			g.prompt("update the upload client")
			g.write(file)
			g.afterAgent("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)
			if got := g.prompt("now the download client"); strings.Contains(got, "without running a test") != nudge {
				t.Fatalf("next prompt = %s", got)
			}
		})
	}
}
