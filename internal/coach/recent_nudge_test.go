package coach

import (
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func noEnv(string) string { return "" }

func TestRecentNudgeStaysWithItsAccountAndTheOffSwitch(t *testing.T) {
	dir := t.TempDir()
	installGuide(t, dir)
	optIn(t, dir, time.Unix(1_799_000_000, 0))
	if err := config.MarkStateReady(dir); err != nil {
		t.Fatal(err)
	}
	const acctA, acctB = "aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"
	s, ok := Open(dir, acctA, noEnv, prof.Harness, "sess-1", time.Unix(1_800_000_000, 0))
	if !ok {
		t.Fatal("Open refused a valid session")
	}
	for _, in := range []string{"go test ./a", "go test ./b", "go test ./c"} {
		s.Observe(Call{Tool: "Bash", Shape: "go test", Input: in, Failed: true})
	}
	s.Take(prof)
	at := s.Now.Add(time.Minute)
	if got := RecentNudge(dir, acctA, noEnv, prof.Harness, "sess-1", at); got != "coach: fail nudge" {
		t.Fatalf("own account = %q", got)
	}
	if got := RecentNudge(dir, acctB, noEnv, prof.Harness, "sess-1", at); got != "" {
		t.Fatalf("another account saw the nudge: %q", got)
	}
	off := func(k string) string {
		if k == OffEnv {
			return "off"
		}
		return ""
	}
	if got := RecentNudge(dir, acctA, off, prof.Harness, "sess-1", at); got != "" {
		t.Fatalf("nudge shown with %s=off: %q", OffEnv, got)
	}
}
