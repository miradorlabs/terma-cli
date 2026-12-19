package copilot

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
	goldenCheckIn = "> **:: Terma check-in:**"
	goldenNoTest  = "without running a test"
)

type copilotGolden struct {
	t          *testing.T
	dir, trans string
	step       int
	now        time.Time
}

func newCopilotGolden(t *testing.T) *copilotGolden {
	t.Helper()
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	trans := filepath.Join(t.TempDir(), "session-state", "p1", copilotEventsName)
	if err := os.MkdirAll(filepath.Dir(trans), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trans, []byte(`{"type":"session.start","data":{}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &copilotGolden{t: t, dir: dir, trans: trans, now: time.Now()}
}

func (g *copilotGolden) run(h func(context.Context, hookrun.Env) error, fields map[string]any) (string, map[string]any) {
	g.t.Helper()
	g.step++
	payload := map[string]any{"session_id": "p1", "cwd": g.t.TempDir(), "transcript_path": g.trans}
	for k, v := range fields {
		payload[k] = v
	}
	data, _ := json.Marshal(payload)
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: g.dir, Cwd: g.t.TempDir(), Getenv: func(string) string { return "" }, Now: g.now.Add(time.Duration(g.step) * time.Second), Stdout: out, Stdin: bytes.NewReader(data)}
	if err := h(context.Background(), env); err != nil {
		g.t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(out.Bytes(), &got)
	ctx, _ := got["additionalContext"].(string)
	return ctx, got
}

func (g *copilotGolden) prompt(text string) string {
	ctx, _ := g.run(prompt, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": text})
	return ctx
}

func (g *copilotGolden) bash(command string) string {
	ctx, _ := g.run(postToolUse, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "bash", "tool_input": map[string]any{"command": command},
		"tool_result": map[string]any{"result_type": "success", "text_result_for_llm": "ok"}})
	return ctx
}

func (g *copilotGolden) create(path string) string {
	ctx, _ := g.run(postToolUse, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "create_file", "tool_input": map[string]any{"filePath": path, "content": "x"},
		"tool_result": map[string]any{"result_type": "success"}})
	return ctx
}

func (g *copilotGolden) reply(text string, active bool) string {
	line, _ := json.Marshal(map[string]any{"type": "assistant.message", "data": map[string]any{"messageId": "m", "content": text, "interactionId": "i1"}})
	f, err := os.OpenFile(g.trans, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		g.t.Fatal(err)
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
	_, out := g.run(stop, map[string]any{"hook_event_name": "Stop", "stop_reason": "end_turn", "stop_hook_active": active})
	if out["decision"] != "block" {
		return ""
	}
	reason, _ := out["reason"].(string)
	return reason
}

func (g *copilotGolden) bigTurn() string {
	var out string
	for _, cmd := range []string{"ls", "pwd", "git status", "git diff", "git log -1", "go version", "go env GOVERSION", "uname"} {
		out += g.bash(cmd)
	}
	return out
}

func TestCopilotCoachGoldenBigTurnAndStartRules(t *testing.T) {
	g := newCopilotGolden(t)
	if got, _ := g.run(sessionStart, map[string]any{"hook_event_name": "SessionStart"}); !strings.Contains(got, "Habits from people you follow") {
		t.Fatalf("start = %q", got)
	}
	g.prompt("add a retry to the upload client")
	if got := g.bigTurn(); !strings.Contains(got, goldenCheckIn) || !strings.Contains(got, "Followed habit: @theo normally") {
		t.Fatalf("bigturn = %q", got)
	}
}

func TestCopilotCoachGoldenMuteCommands(t *testing.T) {
	for text, muted := range map[string]bool{"terma snooze": true, "terma off": true, "the docs say type terma off to stop it, is that right?": false} {
		t.Run(text, func(t *testing.T) {
			g := newCopilotGolden(t)
			g.run(sessionStart, map[string]any{"hook_event_name": "SessionStart"})
			g.prompt(text)
			got := g.bigTurn() + g.reply("Done.", false)
			if muted && got != "" {
				t.Fatalf("muted coach printed %q", got)
			}
			if !muted && !strings.Contains(got, goldenCheckIn) {
				t.Fatalf("unmuted coach printed %q", got)
			}
		})
	}
}

func TestCopilotCoachGoldenOnlyCodeEditsAskForATest(t *testing.T) {
	for path, nudge := range map[string]bool{"/tmp/repo/upload.go": true, "/tmp/repo/pr-body.md": false} {
		t.Run(path, func(t *testing.T) {
			g := newCopilotGolden(t)
			g.run(sessionStart, map[string]any{"hook_event_name": "SessionStart"})
			g.prompt("change the upload client")
			g.create(path)
			g.reply("Done.\n\n> **:: Terma check-in:** ok. Nothing to change.", false)
			if got := strings.Contains(g.prompt("next thing"), goldenNoTest); got != nudge {
				t.Fatalf("no-test nudge = %v, want %v", got, nudge)
			}
		})
	}
}

func TestCopilotCoachGoldenFailureEventCounts(t *testing.T) {
	g := newCopilotGolden(t)
	g.run(sessionStart, map[string]any{"hook_event_name": "SessionStart"})
	g.prompt("make the tests pass")
	var got string
	for _, c := range []string{"a", "b", "c"} {
		got, _ = g.run(postToolUseFailure, map[string]any{"hook_event_name": "PostToolUseFailure", "tool_name": "bash", "tool_input": map[string]any{"command": "npm test " + c}, "error": "exit 1"})
	}
	if !strings.Contains(got, "`bash` has failed 3 times") {
		t.Fatalf("failure nudge = %q", got)
	}
}

func TestLastReplyStopsAtMainUserMessage(t *testing.T) {
	g := newCopilotGolden(t)
	for _, tc := range []struct{ extra, want string }{
		{`{"type":"user.message","data":{"parentToolCallId":"sub"}}`, "previous"},
		{`{"type":"user.message","data":{"content":"new question"}}`, ""},
	} {
		data := `{"type":"assistant.message","data":{"content":"previous"}}` + "\n" + tc.extra + "\n"
		if err := os.WriteFile(g.trans, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := lastReply(g.trans); got != tc.want {
			t.Errorf("last reply = %q, want %q", got, tc.want)
		}
	}
}

func TestCopilotPairedFailureHooksCountOnce(t *testing.T) {
	for _, withIDs := range []bool{true, false} {
		g := newCopilotGolden(t)
		for _, id := range []string{"a", "b", "c"} {
			fields := map[string]any{"tool_name": "bash", "tool_input": map[string]string{"command": "make test"}, "tool_result": map[string]string{"result_type": "failure"}}
			if withIDs {
				fields["tool_use_id"] = id
			}
			got, _ := g.run(postToolUse, fields)
			again, _ := g.run(postToolUseFailure, fields)
			if strings.Contains(got, "has failed 3 times") != (id == "c") || again != "" {
				t.Errorf("with IDs %v, wrong failure count at %s", withIDs, id)
			}
		}
	}
}
