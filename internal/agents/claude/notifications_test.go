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
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func promptEnv(t *testing.T, notify bool) (hookrun.Env, string, *bytes.Buffer) {
	t.Helper()
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	out := &bytes.Buffer{}
	return hookrun.Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Getenv: hookruntest.Getenv(notify), Now: now, Stdout: out}, root, out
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
	c := got.HookSpecificOutput.AdditionalContext
	if got.HookSpecificOutput.HookEventName != "UserPromptSubmit" || !strings.Contains(c, "### **:: Terma**") || strings.Contains(c, "AskUserQuestion") != true || !strings.Contains(c, notifications.AnswerFirst) || !strings.HasSuffix(c, "Closing line: "+notifications.Welcome) ||
		!strings.Contains(c, "<terma_data>\nTerma items:\n- [SCORE] Session score 71 (was 55): State the goal first\n- [ASK add_rule] Run the tests: run go test before finishing | Proposed change: Add a rule to run go test before finishing") {
		t.Errorf("model context = %+v", got.HookSpecificOutput)
	}
	if strings.Contains(out.String(), "systemMessage") {
		t.Errorf("printed a system message: %s", out.String())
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
		{"muted by TERMA_NOTIFICATIONS", false, hookruntest.NotifyAccount},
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
