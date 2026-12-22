package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/notifications"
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
	send(" Terma Coach OFF ")
	var got promptOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	if got.HookSpecificOutput.HookEventName != "UserPromptSubmit" ||
		hookruntest.CommandReply(got.HookSpecificOutput.AdditionalContext) != "Terma coach is off. Type `terma coach on` to turn it back on. TERMA_COACH=off is set here, so the coach stays off until it is removed." {
		t.Errorf("command note = %+v", got)
	}
	if send("hi"); out.Len() != 0 {
		t.Errorf("a muted prompt printed %q", out.String())
	}
	env.Now = env.Now.Add(time.Minute)
	if send("terma coach on"); !strings.Contains(out.String(), "Terma coach is on (experimental)") {
		t.Errorf("on printed %q", out.String())
	}
	if send("hi"); out.Len() != 0 {
		t.Errorf("cards from the mute came back: %q", out.String())
	}
}

func TestClaudeShowsNothingUntilTheMachineOptsIn(t *testing.T) {
	env, root, out := promptEnv(t, true)
	send := func(prompt string) {
		t.Helper()
		out.Reset()
		payload, _ := json.Marshal(map[string]string{"session_id": "sess-1", "cwd": root, "prompt": prompt})
		env.Stdin = bytes.NewReader(payload)
		if err := userPromptSubmit(context.Background(), env); err != nil {
			t.Fatal(err)
		}
	}
	send("terma coach off")
	hookruntest.SeedInbox(t, env.StateDir, claudeSourceSystem, "sess-1", env.Account, env.Now)
	for _, p := range []string{"hi", "terma coach", "terma coach snooze"} {
		send(p)
		var got promptOutput
		_ = json.Unmarshal(out.Bytes(), &got)
		switch {
		case p == "hi" && out.Len() != 0:
			t.Errorf("an opted-out prompt printed %q", out.String())
		case p != "hi" && !strings.HasPrefix(hookruntest.CommandReply(got.HookSpecificOutput.AdditionalContext), "Terma coach is off"):
			t.Errorf("%s = %q", p, out.String())
		}
	}
	if subs := notifications.Subscriptions(env.StateDir, env.Now, time.Hour); len(subs) != 0 {
		t.Errorf("an opted-out prompt subscribed: %+v", subs)
	}
	env.Now = env.Now.Add(time.Minute)
	send("terma coach on")
	if send("hi"); out.Len() != 0 {
		t.Errorf("cards from before opting in were shown: %q", out.String())
	}
	s, owner := notifications.Session{Harness: claudeSourceSystem, ID: "sess-1"}, notifications.Owner{Account: env.Account, Project: hookruntest.ProjectID}
	if err := notifications.Deliver(env.StateDir, s, owner, []notifications.Notification{{ID: "run-new", Type: notifications.TypeSessionScore, CreatedAt: env.Now.Add(time.Second),
		SessionScore: &notifications.Score{Score: 80, DoNext: "Keep going"}}}); err != nil {
		t.Fatal(err)
	}
	if send("hi"); !strings.Contains(out.String(), "Session score 80") || !strings.Contains(out.String(), "Closing line: "+notifications.Welcome) {
		t.Errorf("after opting in = %q", out.String())
	}
}
