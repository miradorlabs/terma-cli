package hookrun_test

import (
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
		env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Account: account, Getenv: func(string) string { return "" }}
		if _, ok := env.OpenCoach("claude-code", "s1"); ok != want {
			t.Errorf("account %q: open = %v, want %v", account, ok, want)
		}
	}
}
