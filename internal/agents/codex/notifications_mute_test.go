package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCodexBlocksTheMutePhrase(t *testing.T) {
	env, root, out := promptEnv(t, true)
	payload, _ := json.Marshal(map[string]string{"session_id": "sess-1", "cwd": root, "prompt": "terma snooze 1h"})
	env.Stdin = bytes.NewReader(payload)
	if err := userPromptSubmit(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	if reason, _ := got["reason"].(string); len(got) != 2 || got["decision"] != "block" || !strings.HasPrefix(reason, "Terma coach paused until ") || !strings.HasSuffix(reason, "Type `terma on` to resume sooner. TERMA_COACH=off is set here, so the coach stays off until it is removed.") {
		t.Errorf("block = %v", got)
	}
}
