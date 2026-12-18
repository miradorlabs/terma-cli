package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

const (
	goldenCheckIn = "> **Terma check-in:**"
	goldenNoTest  = "without running a test"
)

type grokGolden struct {
	t    *testing.T
	dir  string
	step int
	now  time.Time
}

func newGrokGolden(t *testing.T) *grokGolden {
	t.Helper()
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	return &grokGolden{t: t, dir: dir, now: time.Now()}
}

func (g *grokGolden) run(h func(context.Context, hookrun.Env) error, fields map[string]any) (string, blockOutput) {
	g.t.Helper()
	g.step++
	payload := map[string]any{"session_id": "01a20a07-3e68-74e1-91d1-18ba6bd8f10a", "cwd": g.t.TempDir(), "permission_mode": "default"}
	for k, v := range fields {
		payload[k] = v
	}
	data, _ := json.Marshal(payload)
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: g.dir, Cwd: g.t.TempDir(), Getenv: func(string) string { return "" }, Now: g.now.Add(time.Duration(g.step) * time.Second), Stdout: out, Stdin: bytes.NewReader(data)}
	if err := h(context.Background(), env); err != nil {
		g.t.Fatal(err)
	}
	var ctx notifyOutput
	var block blockOutput
	_ = json.Unmarshal(out.Bytes(), &ctx)
	_ = json.Unmarshal(out.Bytes(), &block)
	return ctx.HookSpecificOutput.AdditionalContext, block
}

func (g *grokGolden) prompt(text string) blockOutput {
	_, b := g.run(userPromptSubmit, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": text})
	return b
}

func (g *grokGolden) shell(id, command string) string {
	ctx, _ := g.run(postToolUse, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "run_terminal_command", "tool_use_id": id,
		"tool_input": map[string]any{"command": command}, "tool_response": map[string]any{"output": "ok", "exit_code": 0}})
	return ctx
}

func (g *grokGolden) write(id, path string) string {
	ctx, _ := g.run(postToolUse, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "write", "tool_use_id": id, "tool_input": map[string]any{"path": path, "content": "x"}})
	return ctx
}

func (g *grokGolden) reply(text string, active bool) string {
	_, b := g.run(stop, map[string]any{"hook_event_name": "Stop", "last_assistant_message": text, "stop_hook_active": active})
	if b.Decision != "block" {
		return ""
	}
	return b.Reason
}

func (g *grokGolden) bigTurn(prefix string) string {
	first := g.shell(prefix+"1", "ls")
	g.shell(prefix+"2", "pwd")
	return first + g.shell(prefix+"3", "git status")
}

func TestGrokCoachGoldenBigTurnAndRules(t *testing.T) {
	g := newGrokGolden(t)
	g.prompt("add a retry to the upload client")
	got := g.bigTurn("a")
	if !strings.Contains(got, "Habits from people you follow") || !strings.Contains(got, goldenCheckIn) {
		t.Fatalf("first turn = %q", got)
	}
	if !strings.Contains(got[strings.Index(got, "Terma coach: a big task"):], "Followed habit: @theo normally") {
		t.Fatalf("bigturn nudge names no habit: %q", got)
	}
}

func TestGrokCoachGoldenStopBackstopContinuesOnce(t *testing.T) {
	g := newGrokGolden(t)
	g.prompt("add a retry to the upload client")
	g.bigTurn("a")
	if got := g.reply("Done.", false); !strings.Contains(got, "has none") {
		t.Fatalf("stop = %q", got)
	}
	if got := g.reply("Done.", false); got != "" {
		t.Fatalf("second stop = %q", got)
	}
	g.prompt("now the download client")
	g.bigTurn("b")
	if got := g.reply("Done.", true); got != "" {
		t.Fatalf("active stop = %q", got)
	}
	g.prompt("and the cache client")
	g.shell("c1", "ls")
	if got := g.reply("Done.\n\n> **Terma check-in:** fine. Nothing to change.", false); got != "" {
		t.Fatalf("a reply with the line was continued: %q", got)
	}
}

func TestGrokCoachGoldenMuteCommands(t *testing.T) {
	for text, muted := range map[string]bool{"terma snooze": true, "terma off": true, "the docs say type terma off to stop it, is that right?": false} {
		t.Run(text, func(t *testing.T) {
			g := newGrokGolden(t)
			if b := g.prompt(text); (b.Decision == "block") != muted {
				t.Fatalf("prompt block = %+v", b)
			}
			got := g.bigTurn("a") + g.reply("Done.", false)
			if muted && got != "" {
				t.Fatalf("muted coach printed %q", got)
			}
			if !muted && !strings.Contains(got, goldenCheckIn) {
				t.Fatalf("unmuted coach printed %q", got)
			}
		})
	}
}

func TestGrokCoachGoldenOnlyCodeEditsAskForATest(t *testing.T) {
	for path, nudge := range map[string]bool{"/tmp/repo/upload.go": true, "/tmp/repo/pr-body.md": false} {
		t.Run(path, func(t *testing.T) {
			g := newGrokGolden(t)
			g.prompt("change the upload client")
			g.write("w1", path)
			g.reply("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)
			g.prompt("next thing")
			if got := strings.Contains(g.shell("r1", "ls"), goldenNoTest); got != nudge {
				t.Fatalf("no-test nudge = %v, want %v", got, nudge)
			}
		})
	}
}

func TestGrokCoachGoldenShellTestRunCounts(t *testing.T) {
	g := newGrokGolden(t)
	g.prompt("change the upload client")
	g.write("w1", "/tmp/repo/upload.go")
	g.shell("t1", "go test ./internal/upload/...")
	g.reply("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)
	g.prompt("next thing")
	if got := g.shell("r1", "ls"); strings.Contains(got, goldenNoTest) {
		t.Fatalf("tested turn nudged: %q", got)
	}
}
