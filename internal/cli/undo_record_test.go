package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/shellrc"
)

// installStatusLine puts terma's status line in front of the developer's in Claude Code's settings.
func installStatusLine(t *testing.T) {
	t.Helper()
	for _, s := range testApp.agents.With[agents.StatusLiner]() {
		if _, err := s.InstallStatusLine(); err != nil {
			t.Fatal(err)
		}
	}
}

// An agent's home that only setup's record names is found again after a cleanup that restored
// its exporter and then failed, by a command without the variable that names it.
func TestCleanupFinishesAHomeItFailedIn(t *testing.T) {
	home, configDir, stateDir, _ := setupEnvironment(t)
	releaseVersion(t)
	custom := filepath.Join(home, "custom")
	settings := filepath.Join(custom, "settings.json")
	writeFile(t, settings, `{"statusLine":{"type":"command","command":"my-line"}}`)
	t.Setenv("CLAUDE_CONFIG_DIR", custom)
	seedRelayExporters(t, stateDir, "claude")
	installStatusLine(t)
	installHooks(t, "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	record := filepath.Join(configDir, config.SetupDir, "claude-statusline.json")
	good := readFile(t, record)
	writeFile(t, record, "{")
	if out, err := runTerma(t, "update", "--refresh"); err == nil {
		t.Fatalf("cleanup with a damaged record succeeded:\n%s", out)
	}
	if strings.Contains(readFile(t, settings), claim.DefaultAddr) {
		t.Fatal("the exporter waits for the rest")
	}
	writeFile(t, record, good)
	if out, err := runTerma(t, "update", "--refresh"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if after := readFile(t, settings); !strings.Contains(after, "my-line") || strings.Contains(after, "terma") {
		t.Errorf("the second cleanup left:\n%s", after)
	}
	if entries, _ := os.ReadDir(configDir); len(entries) > 0 {
		t.Errorf("records were left: %v", entries)
	}
}

// A home that is away, as on a drive not mounted, keeps its record while another agent is
// cleaned, and is restored by the first command once it is back.
func TestCleanupKeepsTheRecordOfAHomeThatIsAway(t *testing.T) {
	home, _, stateDir, _ := setupEnvironment(t)
	releaseVersion(t)
	custom, away := filepath.Join(home, "drive"), filepath.Join(home, "away")
	const mine = "[otel]\nexporter = { otlp-http = { endpoint = \"https://mine.example\", protocol = \"binary\" } }\n"
	writeFile(t, filepath.Join(custom, "config.toml"), mine)
	t.Setenv("CODEX_HOME", custom)
	seedRelayExporters(t, stateDir, "codex", "claude")
	t.Setenv("CODEX_HOME", "")
	if err := os.Rename(custom, away); err != nil {
		t.Fatal(err)
	}
	_, _ = runTerma(t, "doctor")
	if err := os.Rename(away, custom); err != nil {
		t.Fatal(err)
	}
	_, _ = runTerma(t, "doctor")
	if after := readFile(t, filepath.Join(custom, "config.toml")); !strings.Contains(after, "https://mine.example") || strings.Contains(after, claim.DefaultAddr) {
		t.Errorf("Codex after its home came back:\n%s", after)
	}
}

// Two setups shared a home, and the later one's record says what was there before is the
// earlier one's exporter: no cleanup puts that back.
func TestCleanupRestoresNoOtherRelaysExporter(t *testing.T) {
	home, _, _ := sharedHome(t)
	releaseVersion(t)
	for _, digits := range []string{"0123456789abcdef", "fedcba9876543210"} {
		dir := filepath.Join(home, "setup", digits)
		useDirs(t, filepath.Join(dir, "config"), filepath.Join(dir, "state"))
		if out, err := runTerma(t, "update", "--refresh"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	for path, content := range snapshot(t, home) {
		if !strings.HasPrefix(path, filepath.Join(home, "setup")) && strings.Contains(content, claim.DefaultAddr) {
			t.Errorf("%s still sends to a relay:\n%s", path, content)
		}
	}
}

// The shell function runs the terma on PATH: with another one there it is that one's, and an
// edited one is the developer's.
func TestCleanupLeavesTheShellFunctionOfAnotherTerma(t *testing.T) {
	for _, tc := range []string{"ours", "another terma on PATH", "edited"} {
		t.Run(tc, func(t *testing.T) {
			home, _, stateDir, _ := setupEnvironment(t)
			t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
			releaseVersion(t)
			writeFiles(t, stateDir, "relay/token")
			installHooks(t, "copilot")
			rc, _ := shellrc.ShellRC()
			switch tc {
			case "another terma on PATH":
				bin := filepath.Join(home, "bin")
				writeFile(t, filepath.Join(bin, "terma"), "#!/bin/sh\n")
				writeFile(t, filepath.Join(bin, "terma.exe"), "")
				if err := os.Chmod(filepath.Join(bin, "terma"), 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin)
			case "edited":
				writeFile(t, rc.Paths[0], strings.Replace(readFile(t, rc.Paths[0]), "terma launch copilot --", "terma launch copilot -- --banner", 1))
			}
			before := readFile(t, rc.Paths[0])
			out, err := runTerma(t, "teardown", "--yes")
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			after := readFile(t, rc.Paths[0])
			if tc == "ours" {
				if strings.Contains(after, "copilot") {
					t.Errorf("the function stayed:\n%s", after)
				}
			} else if after != before || !strings.Contains(out, "Left the copilot function") {
				t.Errorf("startup file:\n%s\noutput:\n%s", after, out)
			}
		})
	}
}

// npm's terma on PATH is a script that starts the binary in its own package.
func TestNpmsLauncherIsThisTerma(t *testing.T) {
	requireLinks(t)
	pkg := filepath.Join(t.TempDir(), "lib", "node_modules", "@miradorlabs", "terma")
	exe, script := filepath.Join(pkg, "vendor", "terma"), filepath.Join(pkg, "bin", "terma.js")
	writeFile(t, exe, "")
	writeFile(t, script, "")
	link, other := filepath.Join(t.TempDir(), "terma"), filepath.Join(t.TempDir(), "terma")
	if err := os.Symlink(script, link); err != nil {
		t.Fatal(err)
	}
	writeFile(t, other, "")
	app := &App{hookExecutable: func() (string, error) { return exe, nil }}
	if !app.isThis(link) || app.isThis(other) {
		t.Errorf("isThis(npm's link) = %t, isThis(another) = %t", app.isThis(link), app.isThis(other))
	}
}

// A second setup without Claude Code leaves the status line of the first, and the record of it.
func TestCleanupRestoresTheStatusLineOfADeselectedAgent(t *testing.T) {
	home, configDir, stateDir, _ := setupEnvironment(t)
	releaseVersion(t)
	settings := filepath.Join(home, ".claude", "settings.json")
	writeFile(t, settings, `{"statusLine":{"type":"command","command":"my-line"}}`)
	installStatusLine(t)
	recordChosen(t, configDir, "codex")
	seedRelayExporters(t, stateDir, "codex")
	if out, err := runTerma(t, "update", "--refresh"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if after := readFile(t, settings); strings.Contains(after, "terma") || !strings.Contains(after, "my-line") {
		t.Errorf("settings after:\n%s", after)
	}
}

// A link where terma keeps a file is not terma's: cleanup says so, and changes nothing.
func TestCleanupStopsAtALinkedRecord(t *testing.T) {
	requireLinks(t)
	for _, name := range []string{"relay/" + daemon.RunFile, "update/refreshed.json"} {
		t.Run(name, func(t *testing.T) {
			_, _, stateDir, _ := setupEnvironment(t)
			releaseVersion(t)
			writeFiles(t, stateDir, "relay/token", "update/x")
			target := filepath.Join(t.TempDir(), "mine")
			writeFile(t, target, "{}")
			link := filepath.Join(stateDir, filepath.FromSlash(name))
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if out, err := runTerma(t, "teardown", "--yes"); err == nil || !strings.Contains(err.Error(), "is a link") {
				t.Fatalf("%v\n%s", err, out)
			}
			if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 || !claim.Enabled(stateDir) {
				t.Errorf("the link: %v; the token is there: %t", err, claim.Enabled(stateDir))
			}
		})
	}
}
