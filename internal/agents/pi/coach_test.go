package pi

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

const piCore = "Terma coach v10 is observing"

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

func TestPiCoachDeliversTheCoreOnceAndAgainAfterCompaction(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	prompt := func(step int) string { return piCoachRun(t, dir, step, eventCoachPrompt, map[string]any{}) }
	if got := prompt(1); !strings.Contains(got, piCore) {
		t.Fatalf("first = %q", got)
	}
	if got := prompt(2); got != "" {
		t.Fatalf("second = %q", got)
	}
	piCoachRun(t, dir, 3, eventCoachCompact, map[string]any{})
	if got := prompt(4); !strings.Contains(got, piCore) {
		t.Fatalf("after compaction = %q", got)
	}
	if got := prompt(5); got != "" {
		t.Fatalf("after re-delivery = %q", got)
	}
}

func TestPiCoachOffDeliversNothing(t *testing.T) {
	dir := t.TempDir()
	if got := piCoachRun(t, dir, 1, eventCoachPrompt, map[string]any{}); got != "" {
		t.Fatalf("coach never turned on: %q", got)
	}
	hookruntest.CoachOn(t, dir)
	if got := piCoachRun(t, dir, 2, eventCommand, map[string]any{"text": "terma coach off"}); got == "" {
		t.Fatal("terma coach off was not answered")
	}
	if got := piCoachRun(t, dir, 3, eventCoachPrompt, map[string]any{}); got != "" {
		t.Fatalf("coach off: %q", got)
	}
}

func TestPiCommandAnswersOnlyAWholePromptCommand(t *testing.T) {
	for text, answered := range map[string]bool{"terma coach snooze": true, "the docs say type terma coach off to stop it, is that right?": false} {
		dir := t.TempDir()
		hookruntest.CoachOn(t, dir)
		if got := piCoachRun(t, dir, 1, eventCommand, map[string]any{"text": text}); (got != "") != answered {
			t.Errorf("%q answered %q", text, got)
		}
	}
}

func TestPiReplayForwardsEachCompactionToTheCoach(t *testing.T) {
	t.Parallel()
	r := replay(t, recording("1.6.1", "23-two-compactions.1"), replayOptions{})
	hooks := r.hooks(eventCoachCompact)
	if len(hooks) != 2 {
		t.Fatalf("coach-compact hooks = %d, want 2", len(hooks))
	}
	for _, h := range hooks {
		if gstr(h, "session_id") == "" {
			t.Errorf("coach-compact without a session: %v", h)
		}
	}
}

func TestPiGuideReachesAnOpenSession(t *testing.T) {
	for _, event := range []string{eventCoachPrompt, eventCoachTool} {
		t.Run(event, func(t *testing.T) {
			dir := t.TempDir()
			hookruntest.GuideReachesAnOpenSession(t, dir, func() string {
				return piCoachRun(t, dir, int(time.Now().Unix())-1_800_000_000+1, event, map[string]any{})
			})
		})
	}
}
