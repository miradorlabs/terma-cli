package claude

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

func promptEnv(t *testing.T, notify bool) (hookrun.Env, string, *bytes.Buffer) {
	t.Helper()
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, notify, now)
	out := &bytes.Buffer{}
	return hookrun.Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Now: now, Stdout: out}, root, out
}

func submit(t *testing.T, env hookrun.Env, root string) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"session_id": "sess-1", "cwd": root, "hook_event_name": "UserPromptSubmit", "prompt": "hi"})
	env.Stdin = bytes.NewReader(payload)
	if err := userPromptSubmit(context.Background(), env); err != nil {
		t.Fatal(err)
	}
}

func TestClaudePromptShowsNotificationsOnce(t *testing.T) {
	env, root, out := promptEnv(t, true)
	hookruntest.SeedInbox(t, env.StateDir, claudeSourceSystem, "sess-1", env.Account, env.Now)
	submit(t, env, root)
	var got promptOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	if got.HookSpecificOutput == nil || got.HookSpecificOutput.HookEventName != "UserPromptSubmit" ||
		!strings.Contains(got.HookSpecificOutput.AdditionalContext, "- Execute this recommendation: Run the tests: run go test before finishing") ||
		!strings.Contains(got.HookSpecificOutput.AdditionalContext, "- Session score 71 (was 55): State the goal first") {
		t.Errorf("model context = %+v", got.HookSpecificOutput)
	}
	if got.SystemMessage != "Terma: Session score 71 (was 55): State the goal first" {
		t.Errorf("system message = %q", got.SystemMessage)
	}
	out.Reset()
	submit(t, env, root)
	if out.Len() != 0 {
		t.Errorf("printed again: %q", out.String())
	}
}

func TestClaudePromptPrintsNothingWithoutAnInboxForThisAccount(t *testing.T) {
	for _, c := range []struct {
		name   string
		notify bool
		seed   string
	}{
		{"no inbox", true, ""},
		{"another account's inbox", true, "2222222222222222"},
		{"flag off", false, hookruntest.NotifyAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			env, root, out := promptEnv(t, c.notify)
			if c.seed != "" {
				hookruntest.SeedInbox(t, env.StateDir, claudeSourceSystem, "sess-1", c.seed, env.Now)
			}
			submit(t, env, root)
			submit(t, env, root)
			if out.Len() != 0 {
				t.Errorf("printed %q", out.String())
			}
		})
	}
}
