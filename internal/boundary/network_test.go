package boundary

import (
	"slices"
	"testing"
)

var offline = []string{"internal/hooks", "internal/spool", "internal/agents", "internal/coach"}

func TestHooksNeverReachTheNetwork(t *testing.T) {
	t.Parallel()
	for _, p := range listPackages(t) {
		if !slices.ContainsFunc(offline, func(o string) bool { return within(p.ImportPath, o) }) {
			continue
		}
		if slices.Contains(p.Deps, "net/http") {
			t.Errorf("%s reaches net/http: hooks never touch the network; internal/delivery sends the spool", p.ImportPath)
		}
	}
}

func TestHooksNeverReadTheKeychain(t *testing.T) {
	t.Parallel()
	const keychain = "github.com/miradorlabs/terma-cli/internal/account/secret"
	for _, p := range listPackages(t) {
		if !slices.ContainsFunc(offline, func(o string) bool { return within(p.ImportPath, o) }) {
			continue
		}
		if slices.Contains(p.Deps, keychain) {
			t.Errorf("%s reaches the keychain: hooks never read secrets; delivery and the relay do", p.ImportPath)
		}
	}
}
