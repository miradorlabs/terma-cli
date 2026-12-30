package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func requireLinks(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Setup's record names a file by the path it had then; cleanup can find the same file by
// another, through a link, and still gives back what setup replaced.
func TestCleanupRestoresThroughALinkedHome(t *testing.T) {
	requireLinks(t)
	home, _, stateDir, _ := setupEnvironment(t)
	releaseVersion(t)
	custom := filepath.Join(home, "custom")
	settings := filepath.Join(custom, "settings.json")
	writeFile(t, settings, `{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"https://mine.example"}}`)
	if err := os.Symlink(custom, filepath.Join(home, ".claude")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", custom)
	seedRelayExporters(t, stateDir, "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	out, err := runTerma(t, "update", "--refresh")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if after := readFile(t, settings); !strings.Contains(after, "https://mine.example") || strings.Contains(after, "43180") {
		t.Errorf("the developer's exporter is not back:\n%s\n%s", after, out)
	}
	if strings.Contains(out, "Left") {
		t.Errorf("named the file it had restored as left:\n%s", out)
	}
}

// A service that is not shown to be this setup's stays, is named, and is no failure.
func TestCleanupNamesTheServiceItLeaves(t *testing.T) {
	_, _, stateDir, _ := setupEnvironment(t)
	releaseVersion(t)
	writeFiles(t, stateDir, "relay/token")
	prev := testApp.removeRelayService
	t.Cleanup(func() { testApp.removeRelayService = prev })
	testApp.removeRelayService = func(context.Context, string) (bool, error) {
		return false, fmt.Errorf("the definition: %w", service.ErrNotOurs)
	}
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil || !strings.Contains(out, "Left the relay's service: the definition: ") || strings.Contains(out, "Removed the relay service") {
		t.Fatalf("%v\n%s", err, out)
	}
	if selfupdate.NeedsRefresh(stateDir, testApp.version) || testApp.hasLeftovers() {
		t.Error("cleanup would run again for the service it leaves")
	}
}

// copilotHooks installs the Copilot CLI's hooks as the terma at exe did, and returns their file.
func copilotHooks(t *testing.T, exe string) string {
	t.Helper()
	installHooks(t, "copilot")
	a, _ := testApp.agents.Find[agents.UserHooks]("copilot")
	path, err := a.UserHooksPath()
	if err != nil {
		t.Fatal(err)
	}
	if exe != "" {
		self, err := testApp.globalMode(testApp.agents).Terma()
		if err != nil {
			t.Fatal(err)
		}
		before := readFile(t, path)
		writeFile(t, path, strings.ReplaceAll(before, self, exe))
		if readFile(t, path) == before {
			t.Fatalf("the hooks do not name %s:\n%s", self, before)
		}
	}
	return path
}

// The Copilot CLI has no exporter to tell setups apart by, but its hooks name the terma they
// run. Those of another that is still installed stay; those of one that is gone do not.
func TestCleanupLeavesTheHooksOfAnotherTerma(t *testing.T) {
	for _, installed := range []bool{true, false} {
		t.Run(fmt.Sprintf("installed %t", installed), func(t *testing.T) {
			home, _, stateDir, _ := setupEnvironment(t)
			t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
			releaseVersion(t)
			writeFiles(t, stateDir, "relay/token")
			other := filepath.Join(home, "elsewhere", "terma")
			if installed {
				writeFile(t, other, "")
			}
			path := copilotHooks(t, other)
			before := readFile(t, path)
			out, err := runTerma(t, "update", "--refresh")
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			after, _ := os.ReadFile(path)
			if stays := string(after) == before; stays != installed {
				t.Errorf("hooks stayed = %t, want %t\n%s", stays, installed, out)
			}
			if named := strings.Contains(out, "they run another terma"); named != installed {
				t.Errorf("named = %t, want %t:\n%s", named, installed, out)
			}
			if testApp.hasLeftovers() {
				t.Error("cleanup would run again for what it leaves")
			}
		})
	}
}

// Hooks in a folder only an environment variable names go with the first command that has it.
func TestCleanupRunsAgainForHooksItCouldNotSee(t *testing.T) {
	home, _, stateDir, _ := setupEnvironment(t)
	releaseVersion(t)
	writeFiles(t, stateDir, "relay/token")
	t.Setenv("COPILOT_HOME", filepath.Join(home, "cop"))
	path := copilotHooks(t, "")
	t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the hooks went without the variable: %v", err)
	}
	t.Setenv("COPILOT_HOME", filepath.Join(home, "cop"))
	_, _ = runTerma(t, "doctor")
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "hook --user") {
		t.Errorf("the hooks survived a command that sees them:\n%s", data)
	}
}

// A folder of the developer's behind a link in the place of one terma made keeps its files, and
// so does an extension file that is not what terma writes.
func TestCleanupLeavesPluginFilesItCannotProveAreIts(t *testing.T) {
	requireLinks(t)
	for _, tc := range []struct{ agent, parent, file string }{
		{"gemini", ".gemini/extensions", "terma/gemini-extension.json"},
		{"hermes", ".hermes/plugins", "terma/plugin.yaml"},
	} {
		for _, linked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s linked %t", tc.agent, linked), func(t *testing.T) {
				home, _, stateDir, _ := setupEnvironment(t)
				t.Setenv("GEMINI_CLI_HOME", home)
				releaseVersion(t)
				seedRelayExporters(t, stateDir, tc.agent)
				parent := filepath.Join(home, filepath.FromSlash(tc.parent))
				file := filepath.Join(parent, filepath.FromSlash(tc.file))
				if linked {
					other := filepath.Join(home, "other")
					if err := os.Rename(parent, other); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(other, parent); err != nil {
						t.Fatal(err)
					}
				} else {
					writeFile(t, file, readFile(t, file)+"\n# mine\n")
				}
				before := readFile(t, file)
				out, err := runTerma(t, "update", "--refresh")
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				if after, _ := os.ReadFile(file); string(after) != before {
					t.Errorf("%s became %q", tc.file, after)
				}
				if !strings.Contains(out, "Left ") {
					t.Errorf("did not name what it left:\n%s", out)
				}
			})
		}
	}
}
