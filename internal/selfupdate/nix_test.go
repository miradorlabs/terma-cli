package selfupdate

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const nixStoreTerma = "/nix/store/0123456789abcdfghijklmnpqrsvwxyz-terma-1.0.0/bin/terma"

func TestANixStorePathIsManagedByNixFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, exe, resolved, goos string
		nix                       bool
	}{
		{"NixOS profile", "/etc/profiles/per-user/dev/bin/terma", nixStoreTerma, "linux", true},
		{"nix-darwin profile", "/Users/dev/.nix-profile/bin/terma", nixStoreTerma, "darwin", true},
		{"store path run directly", nixStoreTerma, nixStoreTerma, "linux", true},
		{"npm layout inside the store", nixStoreTerma, "/nix/store/0123-node/lib/node_modules/@miradorlabs/terma/vendor/terma", "linux", true},
		{"Homebrew layout inside the store", nixStoreTerma, "/nix/store/0123-brew/Cellar/terma/1.0.0/bin/terma", "darwin", true},
		{"windows", `C:\nix\store\0123-terma\bin\terma.exe`, `C:\nix\store\0123-terma\bin\terma.exe`, "windows", false},
		{"the store itself", "/nix/store", "/nix/store", "linux", false},
		{"lookalike", "/opt/nix/store/0123-terma/bin/terma", "/opt/nix/store/0123-terma/bin/terma", "linux", false},
	} {
		m, ok := managedByResolved(tc.exe, tc.resolved, "1.0.0", tc.goos)
		if got := ok && m.Name == "Nix"; got != tc.nix {
			t.Errorf("%s: managed by %+v, %v; want Nix %v", tc.name, m, ok, tc.nix)
			continue
		}
		if tc.nix && (m.Terma != tc.exe || m.Command != "" || len(m.Argv) != 0) {
			t.Errorf("%s: %+v, want terma kept at %s and no command", tc.name, m, tc.exe)
		}
	}
}

func TestANixInstallNeverUpdatesItself(t *testing.T) {
	t.Parallel()
	i := InstallOn(nixStoreTerma, "1.0.0", "linux")
	if i.Method != semconv.TermaInstallMethodNix || i.CanUpdate() {
		t.Fatalf("install = %+v, CanUpdate %v; want nix and not updatable", i, i.CanUpdate())
	}
	if got := i.Automatic(Preferences{Auto: true}, func(string) string { return "" }); got != semconv.TermaUpdateAutoUnsupported {
		t.Fatalf("Automatic = %q, want unsupported", got)
	}
	if got := InstallOn(nixStoreTerma, "v1.0.0-3-g401af35", "linux").Method; got != semconv.TermaInstallMethodSource {
		t.Fatalf("a development build in the store = %q, want source", got)
	}
}

func TestANixInstallIsToldToUpdateThroughNix(t *testing.T) {
	t.Parallel()
	cache := Cache{Latest: "1.0.1"}
	if got := notice(cache, "1.0.0", semconv.TermaInstallMethodNix); !strings.Contains(got, "Update it through your Nix configuration.") || strings.Contains(got, "terma update") {
		t.Fatalf("Nix notice = %q", got)
	}
	if got := notice(cache, "1.0.0", semconv.TermaInstallMethodScript); !strings.Contains(got, "Run `terma update`.") {
		t.Fatalf("script notice = %q", got)
	}
	if runtime.GOOS == "windows" {
		return
	}

	stateDir := t.TempDir()
	SaveCache(stateDir, Cache{CheckedAt: time.Now(), Current: "1.0.0", Latest: "1.0.1", Published: time.Now().Add(-2 * SoakTime)})
	c := &Client{Version: "1.0.0", BaseURL: "http://127.0.0.1:1"}
	o := c.auto(context.Background(), time.Hour, t.TempDir(), stateDir, nixStoreTerma, nil)
	if o.Installed != "" || !strings.Contains(o.Notice, "Nix configuration") {
		t.Fatalf("outcome = %+v, want only the Nix notice", o)
	}
}
