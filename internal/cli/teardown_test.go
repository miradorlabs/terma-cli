package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	termaproject "github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func TestTeardownRequiresConfirmationWithoutATerminal(t *testing.T) {
	_, _, stateDir, _ := nateTestEnvironment(t)
	relayDir := filepath.Join(stateDir, claim.DirName)
	if err := os.MkdirAll(relayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "teardown")
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("teardown without confirmation = %v, output %q", err, out)
	}
	if _, err := os.Stat(relayDir); err != nil {
		t.Fatalf("teardown changed state before confirmation: %v", err)
	}
}

// Teardown undoes setup and nothing more: the relay's state and the hooks' go, so no hook
// starts the relay again, while the sign-in and the repository's binding stay.
func TestTeardownStopsTheRelayAndKeepsTheSignIn(t *testing.T) {
	_, configDir, stateDir, workspace := nateTestEnvironment(t)
	relayDir := filepath.Join(stateDir, claim.DirName)
	if err := os.MkdirAll(relayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relayDir, "token"), []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(configDir, "credentials.json")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentials, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// What hooks kept, which only hooks would prune, and the policy they ran under.
	hookState := []string{
		filepath.Join(stateDir, termaproject.WorkspacesDir, "h", "store.lock"),
		filepath.Join(stateDir, spool.Dir, "events.jsonl"),
		filepath.Join(stateDir, config.PoliciesDir, "team.json"), filepath.Join(stateDir, config.PoliciesDir, "team.json.lock"),
	}
	for _, dir := range testApp.hookStateDirs() {
		hookState = append(hookState, filepath.Join(stateDir, dir, "a.json"))
	}
	for _, path := range hookState {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The folder setup's records leave once each is restored.
	setupDir := filepath.Join(configDir, config.SetupDir)
	if err := os.MkdirAll(setupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binding := filepath.Join(workspace, ".terma", "settings.json")
	if err := os.MkdirAll(filepath.Dir(binding), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binding, []byte(`{"version":1,"project":{"id":"p"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	for range 2 { // safe to run again
		out, err := runTerma(t, "teardown", "--yes")
		if err != nil {
			t.Fatalf("teardown: %v\n%s", err, out)
		}
		if !strings.Contains(out, "terma is torn down on this machine.") {
			t.Fatalf("teardown output unexpected:\n%s", out)
		}
	}
	requireOnlyRelayLock(t, stateDir)
	if claim.Enabled(testApp.stateDir) {
		t.Error("hooks would still claim sessions for the relay")
	}
	for _, path := range hookState {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s survived teardown: %v", path, err)
		}
	}
	if _, err := os.Stat(setupDir); !os.IsNotExist(err) {
		t.Errorf("teardown left the emptied %s: %v", setupDir, err)
	}
	for _, kept := range []string{credentials, binding} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("teardown removed %s: %v", kept, err)
		}
	}
}

// requireOnlyRelayLock fails unless all that is left of the relay is its lock, which a newer
// terma's setup may be waiting on.
func requireOnlyRelayLock(t *testing.T, stateDir string) {
	t.Helper()
	entries, err := os.ReadDir(claim.Dir(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != daemon.LockFile {
			t.Errorf("the relay's %s survived", e.Name())
		}
	}
}

// A restoration that fails stops teardown before the relay's state goes.
func TestTeardownStopsWhenAnAgentCannotBeRestored(t *testing.T) {
	home, _, stateDir, _ := nateTestEnvironment(t)
	relayDir := filepath.Join(stateDir, claim.DirName)
	if err := os.MkdirAll(relayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	claudeSettings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(claudeSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeSettings, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "teardown", "--yes")
	if err == nil || !strings.Contains(err.Error(), "restore Claude Code") {
		t.Fatalf("teardown with unreadable agent settings = %v, output %q", err, out)
	}
	if _, err := os.Stat(relayDir); err != nil {
		t.Fatalf("the relay's state went although restoration failed: %v", err)
	}
}

// --sign-out with an API key has no session to revoke, so teardown refuses before it changes anything.
func TestTeardownSignOutWithAnAPIKeyChangesNothing(t *testing.T) {
	_, _, stateDir, _ := nateTestEnvironment(t)
	relayDir := filepath.Join(stateDir, claim.DirName)
	if err := os.MkdirAll(relayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERMA_API_KEY", "ter_srv_0123456789abcdef")
	out, err := runTerma(t, "teardown", "--sign-out", "--yes")
	if err == nil || !strings.Contains(err.Error(), "TERMA_API_KEY") {
		t.Fatalf("teardown --sign-out with an API key = %v, output %q", err, out)
	}
	if _, err := os.Stat(relayDir); err != nil {
		t.Fatalf("teardown changed state before refusing: %v", err)
	}
}

func seedRelayExporters(t *testing.T, stateDir string, names ...string) {
	t.Helper()
	token := "tok-0123456789abcdef"
	if err := os.MkdirAll(filepath.Dir(claim.TokenPath(stateDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim.TokenPath(stateDir), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := agents.RelayConfig{Endpoint: "http://" + claim.DefaultAddr, Token: token, HookCommand: []string{"terma", "hook"}}
	for _, name := range names {
		e, ok := testApp.agents.Find[agents.RelayExporter](name)
		if !ok {
			t.Fatalf("no relay exporter %q", name)
		}
		if _, err := e.ConfigureRelay(t.Context(), cfg); err != nil {
			t.Fatalf("configure %s: %v", name, err)
		}
	}
}

// Teardown removes the plugins an earlier 0.3.x setup wrote as an agent's relay exporter.
func TestTeardownRemovesTheRelayPlugins(t *testing.T) {
	home, _, stateDir, _ := nateTestEnvironment(t)
	t.Setenv("GEMINI_CLI_HOME", home)
	seedRelayExporters(t, stateDir, "pi", "dsh", "gemini")
	plugins := []string{
		filepath.Join(home, ".pi", "agent", "extensions", "terma.ts"),
		filepath.Join(home, ".dsh", "plugins", "terma-relay.mjs"),
		filepath.Join(home, ".gemini", "extensions", "terma"),
	}
	for _, p := range plugins {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("seed wrote no %s: %v", p, err)
		}
	}
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	for _, p := range plugins {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived teardown: %v", p, err)
		}
	}
	if settings, _ := os.ReadFile(filepath.Join(home, ".gemini", "settings.json")); strings.Contains(string(settings), "otlpEndpoint") {
		t.Errorf("Gemini CLI still exports to the relay:\n%s", settings)
	}
	if !strings.Contains(out, "Gemini CLI no longer sends to the local relay") {
		t.Errorf("teardown did not say what it removed:\n%s", out)
	}
}

// A file that does not hold this setup's relay token is the developer's, or belongs to
// another setup sharing the home: teardown leaves it and says so.
func TestTeardownLeavesFilesItCannotProveAreIts(t *testing.T) {
	home, _, stateDir, _ := nateTestEnvironment(t)
	t.Setenv("GEMINI_CLI_HOME", home)
	seedRelayExporters(t, stateDir, "pi", "dsh", "gemini", "opencode", "hermes")
	opencode, err := harnessOf(t, "opencode").ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	files := []string{
		filepath.Join(home, ".pi", "agent", "extensions", "terma.ts"),
		filepath.Join(home, ".dsh", "plugins", "terma-relay.mjs"),
		filepath.Join(home, ".dsh", "cordis.patch.yml"),
		filepath.Join(home, ".gemini", "extensions", "terma", "gemini-extension.json"),
		filepath.Join(home, ".gemini", "settings.json"),
		filepath.Join(home, ".hermes", "plugins", "terma", "__init__.py"),
		opencode,
	}
	// A copy of this setup's token beside the plugin proves nothing about the plugin.
	stale := filepath.Join(home, ".hermes", "plugins", "terma", "__init__.py.bak")
	if err := os.WriteFile(stale, []byte("another-setups-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	files = append(files, stale)
	for _, token := range []string{"another-setups-token\n", ""} {
		if err := os.MkdirAll(claim.Dir(stateDir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(claim.TokenPath(stateDir), []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := runTerma(t, "teardown", "--yes")
		if err != nil {
			t.Fatalf("teardown with token %q: %v\n%s", token, err, out)
		}
		for _, f := range files {
			if _, err := os.Stat(f); err != nil {
				t.Errorf("teardown with token %q removed %s: %v", token, f, err)
			}
		}
		if !strings.Contains(out, "in place: it does not hold this setup's relay token") {
			t.Errorf("teardown did not name what it left:\n%s", out)
		}
		requireOnlyRelayLock(t, stateDir)
	}
}

// Without the token kept aside nothing recognises the exporters, so a teardown that cannot
// keep it changes nothing, and works once it can.
func TestTeardownStopsWhenItCannotKeepTheToken(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs directory permissions to bind")
	}
	home, _, stateDir, _ := nateTestEnvironment(t)
	t.Setenv("GEMINI_CLI_HOME", home)
	seedRelayExporters(t, stateDir, "gemini")
	extension := filepath.Join(home, ".gemini", "extensions", "terma")
	if err := os.Chmod(stateDir, 0o500); err != nil { // the relay's directory stays writable
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o700) })
	if out, err := runTerma(t, "teardown", "--yes"); err == nil || !strings.Contains(err.Error(), "not disabled yet") {
		t.Fatalf("teardown = %v\n%s", err, out)
	}
	if _, err := os.Stat(extension); err != nil || !claim.Enabled(stateDir) {
		t.Fatalf("a teardown that could not keep the token went on: extension %v, token there %v", err, claim.Enabled(stateDir))
	}
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("retry: %v\n%s", err, out)
	}
	if _, err := os.Stat(extension); !os.IsNotExist(err) {
		t.Errorf("the retry left Gemini's extension: %v", err)
	}
	requireOnlyRelayLock(t, stateDir)
}

// With a damaged token nothing proves the agents' settings are this setup's: teardown leaves
// them, and says that they still export and where to.
func TestTeardownNamesSettingsItCannotProveAreIts(t *testing.T) {
	_, _, stateDir, _ := nateTestEnvironment(t)
	seedRelayExporters(t, stateDir, "claude", "codex")
	if err := os.WriteFile(claim.TokenPath(stateDir), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	for _, name := range []string{"claude", "codex"} {
		path, err := harnessOf(t, name).ConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		if want := "Left " + output.TildePath(path) + " as it is: it exports to http://" + claim.DefaultAddr; !strings.Contains(out, want) {
			t.Errorf("teardown did not say %q:\n%s", want, out)
		}
	}
}

// Teardown restores no exporter setting changed since setup, and names each one.
func TestTeardownNamesTheSettingsItLeft(t *testing.T) {
	_, _, stateDir, _ := nateTestEnvironment(t)
	seedRelayExporters(t, stateDir, "claude")
	path, err := harnessOf(t, "claude").ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	// One setting changed and one deleted: neither is restored, and each is named.
	env := settings["env"].(map[string]any)
	env["OTEL_EXPORTER_OTLP_ENDPOINT"] = "http://collector.example:4318"
	delete(env, "OTEL_LOG_USER_PROMPTS")
	if data, err = json.Marshal(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	for _, key := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_LOG_USER_PROMPTS"} {
		if want := "Did not restore " + key + " in " + output.TildePath(path) + ": it was changed after setup. Check it holds what you want."; !strings.Contains(out, want) {
			t.Errorf("teardown did not name %s:\n%s", key, out)
		}
	}
}
