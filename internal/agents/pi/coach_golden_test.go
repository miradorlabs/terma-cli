package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func piCoachRun(t *testing.T, dir string, step int, event string, payload map[string]any) string {
	t.Helper()
	if _, ok := payload["session_id"]; !ok {
		payload["session_id"] = "pi-sess-1"
	}
	data, _ := json.Marshal(payload)
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: dir, Cwd: dir, Getenv: func(string) string { return "" }, Now: time.Unix(1_800_000_000+int64(step), 0),
		Stdout: out, Stdin: bytes.NewReader(data)}
	if err := (Agent{}).Events()[event](context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestPiCoachGolden(t *testing.T) {
	bash := func(cmd string) map[string]any {
		return map[string]any{"tool": "bash", "input": map[string]any{"command": cmd}}
	}
	t.Run("rules, a check-in, and a stop that never blocks", func(t *testing.T) {
		dir := t.TempDir()
		hookruntest.CoachOn(t, dir)
		if got := piCoachRun(t, dir, 1, "pi-coach-prompt", map[string]any{"prompt": "add a retry to the upload client"}); !strings.Contains(got, "Terma coach v8 is on") {
			t.Fatalf("rules = %q", got)
		}
		var got string
		for i := range 8 {
			got += piCoachRun(t, dir, 2+i, "pi-coach-tool", bash("ls "+strconv.Itoa(i)))
		}
		if !strings.Contains(got, "> `:: Terma check-in`") {
			t.Fatalf("bigturn = %q", got)
		}
		if again := piCoachRun(t, dir, 10, "pi-coach-tool", bash("pwd")); strings.Contains(again, "> `:: Terma check-in`") {
			t.Fatalf("second bigturn in one turn = %q", again)
		}
		if got := piCoachRun(t, dir, 11, "pi-coach-stop", map[string]any{"reply": "Done."}); got != "" {
			t.Fatalf("stop = %q", got)
		}
	})
	t.Run("a markdown-only write is not an untested code change", func(t *testing.T) {
		for file, want := range map[string]bool{"pr-body.md": false, "upload.go": true} {
			dir := t.TempDir()
			hookruntest.CoachOn(t, dir)
			path := filepath.Join(dir, file)
			piCoachRun(t, dir, 1, "pi-coach-prompt", map[string]any{"prompt": "change the upload client"})
			piCoachRun(t, dir, 2, "pi-coach-tool", map[string]any{"tool": "write", "input": map[string]any{"path": path}, "files": []string{path}})
			piCoachRun(t, dir, 3, "pi-coach-stop", map[string]any{"reply": "Done.\n\n> **:: Terma check-in:** ok. Nothing to change."})
			got := piCoachRun(t, dir, 4, "pi-coach-prompt", map[string]any{"prompt": "now the download client"})
			if strings.Contains(got, "without running a test") != want {
				t.Fatalf("%s: next prompt = %q", file, got)
			}
		}
	})
	t.Run("whole-prompt terma coach off and snooze mute; the phrase inside a prompt does not", func(t *testing.T) {
		for cmd, mutes := range map[string]bool{"terma coach off": true, "terma coach snooze": true, "the docs say type terma coach off to stop it, is that right?": false} {
			dir := t.TempDir()
			hookruntest.CoachOn(t, dir)
			piCoachRun(t, dir, 1, "pi-coach-prompt", map[string]any{"prompt": "add a retry to the upload client"})
			answered := piCoachRun(t, dir, 2, "pi-command", map[string]any{"text": cmd})
			if (answered != "") != mutes {
				t.Fatalf("%q answered %q", cmd, answered)
			}
			var got string
			for i := range 8 {
				got += piCoachRun(t, dir, 3+i, "pi-coach-tool", bash("ls "+strconv.Itoa(i)))
			}
			if (got == "") != mutes {
				t.Fatalf("%q: big turn printed %q", cmd, got)
			}
		}
	})
}

func TestPiCoachRoutesToSessionCwd(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	hookruntest.CoachOn(t, dir)
	env := hookrun.Env{StateDir: dir, Cwd: hookruntest.InitRepo(t), Spool: sp, Policy: hookruntest.Admitting(root), Getenv: func(string) string { return "" }, Stdout: &bytes.Buffer{}}
	for _, event := range []string{eventCoachPrompt, eventCoachTool} {
		n := 1
		if event == eventCoachTool {
			n = 8
		}
		for i := range n {
			fields := map[string]any{"cwd": root, "session_id": "pi-1"}
			if event == eventCoachTool {
				fields["tool"], fields["turn_id"], fields["input"] = "bash", "entry_1", map[string]any{"command": "ls " + strconv.Itoa(i)}
			}
			payload, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			env.Stdin = bytes.NewReader(payload)
			if err := (Agent{}).Events()[event](t.Context(), env); err != nil {
				t.Fatal(err)
			}
		}
		evs := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaNudgeEvent)
		if len(evs) != 1 || evs[0].Attrs[semconv.TermaHookEventKey] != event {
			t.Fatalf("%s nudges = %+v", event, evs)
		}
		turn, present := evs[0].Attrs[semconv.TermaTurnIDKey]
		if present != (event == eventCoachTool) || present && turn != "entry_1" {
			t.Fatalf("%s turn = %v", event, turn)
		}
	}
}

func TestPiAbortedEndSkipsCoachStop(t *testing.T) {
	lines := []line{{"e": "_process", "version": "1.6.1"}}
	for _, status := range []string{"aborted", "cancelled", "stop"} {
		msg := map[string]any{"role": "assistant", "content": status, "stopReason": status}
		lines = append(lines, line{"e": "agent_end", "ctx": map[string]any{"sessionId": "s1", "cwd": "/repo", "mode": "tui"}, "event": map[string]any{"aborted": status == "cancelled", "messages": []any{msg}}})
	}
	r := replay(t, writeLines(t, lines), replayOptions{})
	var replies []string
	for _, h := range r.Hooks {
		if h.Event == "pi-coach-stop" {
			replies = append(replies, gstr(h.Payload, "reply"))
		}
	}
	if strings.Join(replies, ",") != "stop" {
		t.Fatalf("stop replies = %v", replies)
	}
}

func TestPiCoachResendsTheGuideAfterCompaction(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	prompt := func(step int) string {
		return piCoachRun(t, dir, step, "pi-coach-prompt", map[string]any{"prompt": "fix the upload retry"})
	}
	if got := prompt(1); !strings.Contains(got, "Terma coach v8 is on") {
		t.Fatalf("first = %q", got)
	}
	if got := prompt(2); strings.Contains(got, "Terma coach v8 is on") {
		t.Fatalf("second = %q", got)
	}
	piCoachRun(t, dir, 3, "pi-coach-compact", map[string]any{})
	if got := prompt(4); !strings.Contains(got, "Terma coach v8 is on") {
		t.Fatalf("after compaction = %q", got)
	}
}

func TestPiReplayForwardsEachCompactionToTheCoach(t *testing.T) {
	t.Parallel()
	r := replay(t, recording("1.6.1", "23-two-compactions.1"), replayOptions{})
	hooks := r.hooks("pi-coach-compact")
	if len(hooks) != 2 {
		t.Fatalf("coach-compact hooks = %d, want 2", len(hooks))
	}
	for _, h := range hooks {
		if gstr(h, "session_id") == "" {
			t.Errorf("coach-compact without a session: %v", h)
		}
	}
}
