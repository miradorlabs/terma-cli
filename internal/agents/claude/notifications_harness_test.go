package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestClaudeKeepsNotificationsForAPersonsTurn(t *testing.T) {
	env, root, out := promptEnv(t, true)
	hookruntest.SeedInbox(t, env.StateDir, claudeSourceSystem, "sess-1", env.Account, env.Now)
	for _, prompt := range []string{
		"<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n</task-notification>",
		"  <system-reminder>a background agent replied</system-reminder>",
	} {
		payload, _ := json.Marshal(map[string]string{"session_id": "sess-1", "cwd": root, "hook_event_name": "UserPromptSubmit", "prompt": prompt})
		env.Stdin = bytes.NewReader(payload)
		if err := userPromptSubmit(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 {
			t.Fatalf("a harness-started turn took the notifications: %q", out.String())
		}
	}
	submit(t, env, root)
	if out.Len() == 0 {
		t.Error("the next turn a person started showed nothing")
	}
}
