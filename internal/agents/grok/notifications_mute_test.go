package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestGrokBlocksTheMutePhrase(t *testing.T) {
	r := newNotifyRig(t, true)
	body, _ := json.Marshal(map[string]any{"session_id": sessA, "cwd": r.root, "hook_event_name": "UserPromptSubmit", "prompt": "terma off"})
	env := r.env
	env.Stdin = bytes.NewReader(body)
	if err := userPromptSubmit(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	var got blockOutput
	if err := json.Unmarshal(r.out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, r.out.String())
	}
	if got.Decision != "block" || got.Reason != "Terma notifications are off. If you ever want them back, type `terma on`." {
		t.Errorf("block = %+v", got)
	}
}
