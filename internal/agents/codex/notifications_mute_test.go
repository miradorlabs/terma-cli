package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"strings"
	"testing"
)

func TestCodexBlocksTheMutePhrase(t *testing.T) {
	env, root, out := promptEnv(t, true)
	payload, _ := json.Marshal(map[string]string{"session_id": "sess-1", "cwd": root, "prompt": "terma coach snooze"})
	env.Stdin = bytes.NewReader(payload)
	if err := userPromptSubmit(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	hso, _ := got["hookSpecificOutput"].(map[string]any)
	note, _ := hso["additionalContext"].(string)
	if reply := hookruntest.CommandReply(note); len(got) != 1 || hso["hookEventName"] != "UserPromptSubmit" || !strings.HasPrefix(reply, "Terma coach paused until ") || !strings.HasSuffix(reply, "Type `terma coach on` to resume sooner. TERMA_COACH=off is set here, so the coach stays off until it is removed.") {
		t.Errorf("command note = %v", got)
	}
}
