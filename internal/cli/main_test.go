package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

// testApp is the command line every test runs, with this build's agents and no other termas.
var testApp = func() *App {
	app := New(builtin.Agents, "dev")
	app.binDirs = func() []string { return nil }
	app.removeRelayService = func(context.Context, string) (bool, error) { return false, nil }
	return app
}()

// TestMain gives the package a private HOME so no test can rewrite the developer's agent
// configuration, nor, where ZDOTDIR moves zsh's startup files out of HOME, their shell's;
// Go's caches stay put, or every test build would recompile the world.
func TestMain(m *testing.M) {
	os.Exit(runIsolated(m))
}

func runIsolated(m *testing.M) int {
	if out, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE", "GOPATH").Output(); err == nil {
		vals := strings.Split(strings.TrimSpace(string(out)), "\n")
		for i, k := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
			if i < len(vals) && vals[i] != "" {
				_ = os.Setenv(k, vals[i])
			}
		}
	}
	home, err := os.MkdirTemp("", "terma-cmd-home")
	if err != nil {
		fmt.Fprintln(os.Stderr, "private home:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(home) }()
	for k, v := range map[string]string{
		"HOME":                home,
		"SHELL":               "/bin/zsh",
		"XDG_CONFIG_HOME":     home + "/.config",
		"CLAUDE_CONFIG_DIR":   home + "/.claude",
		"CODEX_HOME":          home + "/.codex",
		"TERMA_CONFIG_DIR":    home + "/.config/terma",
		"TERMA_STATE_DIR":     home + "/.local/state/terma",
		"GEMINI_CLI_HOME":     home,
		"COPILOT_HOME":        home + "/.copilot",
		"VSCODE_APPDATA":      home + "/.vscode-data",
		"PI_CODING_AGENT_DIR": home + "/.pi/agent",
		"HERMES_HOME":         home + "/.hermes",
		"DSH_HOME":            home + "/.dsh",
		"ZDOTDIR":             home,
		"GIT_CONFIG_NOSYSTEM": "1",
	} {
		_ = os.Setenv(k, v)
	}
	testApp.configure(home+"/.config/terma", home+"/.local/state/terma")
	return m.Run()
}

func harnessOf(t *testing.T, name string) harness.Harness {
	t.Helper()
	e, ok := testApp.agents.Find[agents.Exporting](name)
	if !ok {
		t.Fatalf("no exporting agent %q", name)
	}
	return e.Harness()
}
