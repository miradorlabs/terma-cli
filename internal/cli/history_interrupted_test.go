package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestAWaitingUploadNamesAnInterruptedSignIn(t *testing.T) {
	const hint = "the sign-in was interrupted"
	for _, tc := range []struct {
		name    string
		expired bool
		hints   int
	}{{"interrupted", true, 1}, {"a wait while the sign-in still works", false, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHistoryFixture(t)
			fx.answer(func(f *historyFixture) { f.throttleHeld = 1 })
			cred, err := auth.LoadCredential(testApp.dir, config.DefaultProfile)
			if err != nil {
				t.Fatal(err)
			}
			cred.RefreshInDoubtSince = time.Now().Add(-time.Hour)
			if tc.expired {
				cred.ExpiresAt = time.Now().Add(-time.Hour)
			}
			if err := saveSignIn(testApp.dir, cred); err != nil {
				t.Fatal(err)
			}
			ctx := context.WithValue(context.Background(), keepaliveEveryKey{}, 100*time.Millisecond)
			var out hookWriter
			shown, _ := execWith(t, ctx, &out, "history", "upload", "--offline-wait", "2s")
			waits := strings.Count(shown, "so far)...")
			if got := strings.Count(shown, hint); waits < 2 || got != tc.hints {
				t.Fatalf("%d wait lines and %d hints, want %d:\n%s", waits, got, tc.hints, shown)
			}
			if _, after, ok := strings.Cut(shown, "so far)...\n"); tc.hints > 0 && (!ok || !strings.HasPrefix(strings.TrimSpace(after), hint)) {
				t.Errorf("the hint does not follow the first wait line:\n%s", shown)
			}
		})
	}
}
