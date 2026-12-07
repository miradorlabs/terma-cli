package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const nixStoreTerma = "/nix/store/0123456789abcdfghijklmnpqrsvwxyz-terma-1.2.0/bin/terma"

func TestANixInstallIsUpdatedThroughNix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Nix store paths are POSIX")
	}
	install := selfupdate.InstallOn(nixStoreTerma, "1.2.0", "linux")
	if install.Method != semconv.TermaInstallMethodNix {
		t.Fatalf("method = %q", install.Method)
	}
	for _, auto := range []bool{true, false} {
		if got := updatesSummary(install, auto); got != "through Nix (update through your Nix configuration)" {
			t.Errorf("updatesSummary(auto %v) = %q", auto, got)
		}
	}
	app := New(builtin.Agents, "1.2.0")
	app.dir, app.stateDir = t.TempDir(), t.TempDir()
	if app.relayUpdater(install) != nil || app.updateAuto(install) != semconv.TermaUpdateAutoUnsupported {
		t.Fatalf("a Nix relay updates itself: auto %s", app.updateAuto(install))
	}
	var ran [][]string
	app.runUpdateStep = func(_ context.Context, _ io.Writer, argv ...string) error {
		ran = append(ran, argv)
		return nil
	}
	m, _ := selfupdate.ManagedBy(nixStoreTerma, "1.2.0")
	err := app.upgradeManaged(t.Context(), m, "1.2.0", "1.3.0", io.Discard)
	if err == nil || err.Error() != "this installation is managed by Nix; update it through your Nix configuration" || len(ran) > 0 {
		t.Fatalf("upgradeManaged = %v, ran %v", err, ran)
	}
}

func TestSetupWarnsOfARawNixStorePath(t *testing.T) {
	for _, tc := range []struct {
		exe  string
		warn bool
	}{
		{nixStoreTerma, runtime.GOOS != "windows"},
		{"/etc/profiles/per-user/dev/bin/terma", false},
		{"/home/dev/.nix-profile/bin/terma", false},
	} {
		var out bytes.Buffer
		ui := newSetupUI(&out, false)
		reportNixStorePath(ui, tc.exe)
		ui.printLines()
		got := strings.Contains(out.String(), "nix-collect-garbage can remove it")
		if got != tc.warn || got != ui.warned {
			t.Errorf("%s: warned %v (%v), want %v:\n%s", tc.exe, got, ui.warned, tc.warn, out.String())
		}
	}
}

func TestSetupFromANixStorePathSaysSo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Nix store paths and the helper are POSIX")
	}
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	signInTo(t, gateway, orgA())
	prev := testApp.hookExecutable
	testApp.hookExecutable = func() (string, error) { return nixStoreTerma, nil }
	t.Cleanup(func() { testApp.hookExecutable = prev })
	out, err := runTerma(t, "setup", "--harness", "claude")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Running terma from a Nix store path") {
		t.Fatalf("setup did not warn of the store path:\n%s", out)
	}
	if data, _ := os.ReadFile(os.Getenv("CLAUDE_CONFIG_DIR") + "/settings.json"); !strings.Contains(string(data), "'"+nixStoreTerma+"' relay auth-header --json") {
		t.Fatalf("the helper does not run the hook executable:\n%s", data)
	}
}
