package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestGrokBlocksTheMutePhrase(t *testing.T) {
	r := newNotifyRig(t, true)
	body, _ := json.Marshal(map[string]any{"session_id": sessA, "cwd": r.root, "hook_event_name": "UserPromptSubmit", "prompt": "terma coach off"})
	env := r.env
	env.Stdin = bytes.NewReader(body)
	if err := userPromptSubmit(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	var got blockOutput
	if err := json.Unmarshal(r.out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, r.out.String())
	}
	if got.Decision != "block" || got.Reason != "Terma coach is off. Type `terma coach on` to turn it back on. TERMA_COACH=off is set here, so the coach stays off until it is removed." {
		t.Errorf("block = %+v", got)
	}
}

func TestGrokChildCannotEnableNotifications(t *testing.T) {
	for _, field := range []string{"subagentType", "subagentId"} {
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: t.TempDir(), Cwd: t.TempDir(), Stdout: out}
		body, _ := json.Marshal(map[string]string{"session_id": sessA, "cwd": env.Cwd, field: "scout", "prompt": "terma coach on"})
		env.Stdin = bytes.NewReader(body)
		if err := userPromptSubmit(t.Context(), env); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 || notifications.Enabled(env.StateDir) {
			t.Errorf("delegated task with %s changed settings or was blocked: %s", field, out)
		}
	}
}
