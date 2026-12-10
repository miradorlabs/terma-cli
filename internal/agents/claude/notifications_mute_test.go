package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestClaudeBlocksTheMutePhraseAndDropsWhatArrivesWhileMuted(t *testing.T) {
	env, root, out := promptEnv(t, true)
	hookruntest.SeedInbox(t, env.StateDir, claudeSourceSystem, "sess-1", env.Account, env.Now)
	send := func(prompt string) {
		t.Helper()
		out.Reset()
		payload, _ := json.Marshal(map[string]string{"session_id": "sess-1", "cwd": root, "prompt": prompt})
		env.Stdin = bytes.NewReader(payload)
		if err := userPromptSubmit(context.Background(), env); err != nil {
			t.Fatal(err)
		}
	}
	send(" Terma OFF ")
	var got blockOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	if got.Decision != "block" || got.HookSpecificOutput.HookEventName != "UserPromptSubmit" || !got.HookSpecificOutput.SuppressOriginalPrompt ||
		got.Reason != "Terma notifications are off. If you ever want them back, type `terma on`." {
		t.Errorf("block = %+v", got)
	}
	if send("hi"); out.Len() != 0 {
		t.Errorf("a muted prompt printed %q", out.String())
	}
	if send("terma on"); !strings.Contains(out.String(), "Terma notifications are on.") {
		t.Errorf("on printed %q", out.String())
	}
	if send("hi"); out.Len() != 0 {
		t.Errorf("cards from the mute came back: %q", out.String())
	}
}
