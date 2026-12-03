package e2e

import "testing"

func TestSetupSaysGlobal(t *testing.T) {
	for _, c := range []struct {
		name, out string
		global    bool
	}{
		{"the summary row", "✓ Setup complete\n  ✓ Project    Live\n  ✓ Collects   Every session and commit on this machine.\n", true},
		{"the summary row wrapped", "  ✓ Collects   Every session and commit\n               on this machine.\n", true},
		{"a repository-mode setup", "✓ Setup complete\n  ✓ Project    Live\n  ✓ Repos      github.com/acme/repo\n", false},
		{"another row naming the machine", "  ✓ Check-in   this machine reported to your organization\n", false},
	} {
		if got := setupSaysGlobal(c.out); got != c.global {
			t.Errorf("%s: setupSaysGlobal = %v, want %v", c.name, got, c.global)
		}
	}
}
