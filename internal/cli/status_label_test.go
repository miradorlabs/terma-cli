package cli

import (
	"regexp"
	"strings"
	"testing"
)

func TestEveryStatusLabelIsFollowedByASpace(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	out, err := runTerma(t, "status")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Where your data goes: ") || !strings.Contains(out, "Account:     ") {
		t.Errorf("status rows:\n%s", out)
	}
	if glued := regexp.MustCompile(`(?m)^[A-Z][a-z ]+:[^ \n]`).FindString(out); glued != "" {
		t.Errorf("status prints %q with no space", glued)
	}
}
