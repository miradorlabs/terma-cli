package cli

import (
	"path/filepath"
	"testing"
)

// useConfigDir points testApp, and the agents it registers, at the config directory dir and
// a state directory of its own until the test ends, as Execute does with the ones it
// resolves. The two are kept apart, so state written to the config directory fails a test.
func useConfigDir(t *testing.T, dir string) {
	t.Helper()
	useDirs(t, dir, t.TempDir())
}

// useDirs points testApp at the config directory configDir and the state directory stateDir
// until the test ends.
func useDirs(t *testing.T, configDir, stateDir string) {
	t.Helper()
	prevConfig, prevState := testApp.dir, testApp.stateDir
	testApp.configure(configDir, stateDir)
	t.Cleanup(func() { testApp.configure(prevConfig, prevState) })
}

// setupEnvironment is an empty home of its own, with every agent's directory in it.
func setupEnvironment(t *testing.T) (home, configDir, stateDir, workspace string) {
	t.Helper()
	home = t.TempDir()
	configDir = filepath.Join(home, ".config", "terma")
	stateDir = filepath.Join(home, ".local", "state", "terma")
	workspace = t.TempDir()
	t.Chdir(workspace)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	useDirs(t, configDir, stateDir)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	t.Setenv("HERMES_HOME", filepath.Join(home, ".hermes"))
	t.Setenv("DSH_HOME", filepath.Join(home, ".dsh"))
	return home, configDir, stateDir, workspace
}
