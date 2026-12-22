package cursor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

const (
	goldenCheckIn = "> `:: Terma check-in`"
	goldenNoTest  = "without running a test"
)

type cursorGolden struct {
	t    *testing.T
	dir  string
	step int
	now  time.Time
}

func newCursorGolden(t *testing.T) *cursorGolden {
	t.Helper()
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	return &cursorGolden{t: t, dir: dir, now: time.Now()}
}

func (g *cursorGolden) run(h func(context.Context, hookrun.Env) error, fields map[string]any) string {
	g.t.Helper()
	g.step++
	payload := map[string]any{"conversation_id": "conv-1", "hook_event_name": "x", "workspace_roots": []string{g.t.TempDir()}}
	for k, v := range fields {
		payload[k] = v
	}
	data, _ := json.Marshal(payload)
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: g.dir, Cwd: g.t.TempDir(), Getenv: func(string) string { return "" }, Now: g.now.Add(time.Duration(g.step) * time.Second), Stdout: out, Stdin: bytes.NewReader(data)}
	if err := h(context.Background(), env); err != nil {
		g.t.Fatal(err)
	}
	if out.Len() == 0 {
		return ""
	}
	var ctx coachOutput
	if json.Unmarshal(out.Bytes(), &ctx) == nil && ctx.AdditionalContext != "" {
		return ctx.AdditionalContext
	}
	return out.String()
}

func (g *cursorGolden) prompt(text string) string {
	return g.run(beforeSubmitPrompt, map[string]any{"hook_event_name": "beforeSubmitPrompt", "prompt": text, "generation_id": "gen-1"})
}

func (g *cursorGolden) shell(id, command string) string {
	return g.run(postToolUse, map[string]any{"hook_event_name": "postToolUse", "tool_name": "Shell", "tool_use_id": id, "tool_input": map[string]any{"command": command}})
}

func (g *cursorGolden) write(id, path string) string {
	return g.run(postToolUse, map[string]any{"hook_event_name": "postToolUse", "tool_name": "Write", "tool_use_id": id, "tool_input": map[string]any{"file_path": path, "contents": "x"}})
}

func (g *cursorGolden) reply(text string) string {
	return g.run(afterAgentResponse, map[string]any{"hook_event_name": "afterAgentResponse", "text": text})
}

func (g *cursorGolden) stop(status string, loops int) string {
	return g.run(stop, map[string]any{"hook_event_name": "stop", "status": status, "loop_count": loops})
}

func (g *cursorGolden) bigTurn(prefix string) string {
	var out string
	for i, cmd := range []string{"ls", "pwd", "git status", "git diff", "git log -1", "go version", "go env GOVERSION", "uname"} {
		out += g.shell(prefix+string(rune('1'+i)), cmd)
	}
	return out
}

func TestCursorCoachGoldenBigTurnAndStartRules(t *testing.T) {
	g := newCursorGolden(t)
	if got := g.run(sessionStart, map[string]any{"hook_event_name": "sessionStart"}); !strings.Contains(got, "Terma coach v8 is on") {
		t.Fatalf("start = %s", got)
	}
	g.prompt("add a retry to the upload client")
	got := g.bigTurn("a")
	if !strings.Contains(got, goldenCheckIn) {
		t.Fatalf("bigturn = %s", got)
	}
}

func TestCursorCoachGoldenAbortedStopIsAnInterrupt(t *testing.T) {
	g := newCursorGolden(t)
	g.run(sessionStart, map[string]any{"hook_event_name": "sessionStart"})
	g.prompt("add a retry to the upload client")
	g.shell("a1", "ls")
	if got := g.stop("aborted", 0); got != "" {
		t.Fatalf("aborted stop = %q", got)
	}
	g.prompt("no, only the download client")
	if got := g.shell("b1", "ls"); !strings.Contains(got, "stopped your last turn") {
		t.Fatalf("after abort = %s", got)
	}
}

func TestCursorCoachKeepsNoReplyTextAfterAnAbort(t *testing.T) {
	g := newCursorGolden(t)
	g.prompt("first task")
	g.reply("Done.\n\n> `:: Terma check-in` PRIVATE-LINE\n> PRIVATE-QUOTE")
	g.stop("aborted", 0)
	files, err := filepath.Glob(filepath.Join(g.dir, "coach", "sessions", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("session files = %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "PRIVATE") || !strings.Contains(string(data), `"hinted":true`) {
		t.Fatalf("session state = %s", data)
	}
}

func TestCursorCoachIgnoresAnInterruptedCall(t *testing.T) {
	for _, tc := range []struct {
		interrupted, wantNudge bool
	}{{true, false}, {false, true}} {
		g := newCursorGolden(t)
		g.prompt("first task")
		if tc.interrupted {
			g.run(postToolUseFailure, map[string]any{"hook_event_name": "postToolUseFailure", "tool_name": "Write", "tool_use_id": "w1", "is_interrupt": true, "tool_input": map[string]any{"file_path": "/tmp/a.go"}})
		} else {
			g.write("w1", "/tmp/a.go")
			g.run(postToolUseFailure, map[string]any{"hook_event_name": "postToolUseFailure", "tool_name": "Shell", "tool_use_id": "s1", "is_interrupt": true, "tool_input": map[string]any{"command": "go test ./..."}})
		}
		g.stop("completed", 0)
		g.prompt("second task, something else")
		if got := strings.Contains(g.shell("s2", "ls"), goldenNoTest); got != tc.wantNudge {
			t.Errorf("interrupted write %v: untested-change nudge = %v, want %v", tc.interrupted, got, tc.wantNudge)
		}
	}
}

func TestCursorCoachGoldenMuteCommands(t *testing.T) {
	for prompt, muted := range map[string]bool{
		"terma coach snooze": true,
		"terma coach off":    true,
		"the docs say type terma coach off to stop it, is that right?": false,
	} {
		t.Run(prompt, func(t *testing.T) {
			g := newCursorGolden(t)
			g.run(sessionStart, map[string]any{"hook_event_name": "sessionStart"})
			blocked := g.prompt(prompt)
			var b promptBlock
			if got := json.Unmarshal([]byte(blocked), &b) == nil && !b.Continue && b.UserMessage != ""; got != muted {
				t.Fatalf("prompt output = %q", blocked)
			}
			got := g.bigTurn("a")
			g.reply("Done.")
			got += g.stop("completed", 0)
			if muted && got != "" {
				t.Fatalf("muted coach printed %q", got)
			}
			if !muted && !strings.Contains(got, goldenCheckIn) {
				t.Fatalf("unmuted coach printed %q", got)
			}
		})
	}
}

func TestCursorCoachGoldenOnlyCodeEditsAskForATest(t *testing.T) {
	for path, nudge := range map[string]bool{"/tmp/repo/upload.go": true, "/tmp/repo/pr-body.md": false} {
		t.Run(path, func(t *testing.T) {
			g := newCursorGolden(t)
			g.run(sessionStart, map[string]any{"hook_event_name": "sessionStart"})
			g.prompt("change the upload client")
			g.write("w1", path)
			g.reply("Done.\n\n> **:: Terma check-in:** ok. Nothing to change.")
			g.stop("completed", 0)
			g.prompt("next thing")
			if got := strings.Contains(g.shell("r1", "ls"), goldenNoTest); got != nudge {
				t.Fatalf("no-test nudge = %v, want %v", got, nudge)
			}
		})
	}
}

func TestCursorCoachGoldenATestRunMeansNoTestNudge(t *testing.T) {
	g := newCursorGolden(t)
	g.run(sessionStart, map[string]any{"hook_event_name": "sessionStart"})
	g.prompt("change the upload client")
	g.write("w1", "/tmp/repo/upload.go")
	g.shell("t1", "cd internal/upload && go test ./...")
	g.reply("Done.\n\n> **:: Terma check-in:** ok. Nothing to change.")
	g.stop("completed", 0)
	g.prompt("next thing")
	if got := g.shell("r1", "ls"); strings.Contains(got, goldenNoTest) {
		t.Fatalf("tested turn nudged: %s", got)
	}
}

func TestCursorCoachIgnoresDeniedCalls(t *testing.T) {
	for kind, wantUntested := range map[string]bool{"permission_denied": true, "error": false} {
		g := newCursorGolden(t)
		g.prompt("first task")
		g.write("w1", "/tmp/a.go")
		var got string
		for _, id := range []string{"s1", "s2", "s3"} {
			got += g.run(postToolUseFailure, map[string]any{"hook_event_name": "postToolUseFailure", "tool_name": "Shell", "tool_use_id": id, "failure_type": kind, "tool_input": map[string]any{"command": "go test ./..."}})
		}
		g.stop("completed", 0)
		g.prompt("second task, something else")
		got += g.shell("s4", "ls")
		if untested, failing := strings.Contains(got, goldenNoTest), strings.Contains(got, "has failed 3 times"); untested != wantUntested || failing == wantUntested {
			t.Errorf("%s: untested-change nudge %v, failure nudge %v", kind, untested, failing)
		}
	}
}
