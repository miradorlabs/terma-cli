package hookrun_test

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func TestOpenCoachSitsOutAnUnreadableAccount(t *testing.T) {
	stateDir := t.TempDir()
	hookruntest.CoachOn(t, stateDir)
	for account, want := range map[string]bool{"": true, "acct-a": true, sendas.AccountUnreadable: false} {
		env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Account: account, Stdout: io.Discard, Getenv: func(string) string { return "" }}
		if _, ok := env.OpenCoach("claude-code", "s1"); ok != want {
			t.Errorf("account %q: open = %v, want %v", account, ok, want)
		}
	}
}

func TestTurningTheCoachOnFetchesTheGuideWithoutWaiting(t *testing.T) {
	stateDir := t.TempDir()
	var detached []string
	env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Getenv: func(string) string { return "" }, Detach: func(dir string, args ...string) {
		detached = append(detached, dir+"|"+strings.Join(args, " "))
	}}
	const missing = "No coach guide has been downloaded yet"
	for _, step := range []struct {
		prompt  string
		fetches int
		missing bool
	}{{"terma coach", 0, false}, {"terma coach on", 1, true}, {"terma coach", 1, true}, {"terma coach snooze", 1, false}, {"terma coach off", 1, false}} {
		msg, ok := env.NotificationCommand(step.prompt)
		if !ok || strings.Contains(msg, missing) != step.missing || len(detached) != step.fetches {
			t.Fatalf("%s = %q, %v, detached %q; want missing %v and %d fetches", step.prompt, msg, ok, detached, step.missing, step.fetches)
		}
	}
	if detached[0] != "|coach guide sync" {
		t.Fatalf("detached %q", detached[0])
	}
	hookruntest.CoachOn(t, stateDir)
	env.Now = time.Now()
	if msg, _ := env.NotificationCommand("terma coach"); !strings.HasPrefix(msg, "Terma coach is on.") || strings.Contains(msg, missing) {
		t.Fatalf("with a guide = %q", msg)
	}
}
