package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	termaproject "github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/shellrc"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func TestTeardownRequiresConfirmationWithoutATerminal(t *testing.T) {
	_, _, stateDir, _ := setupEnvironment(t)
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
	_, configDir, stateDir, workspace := setupEnvironment(t)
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
	hash := hookrun.EvidenceID("x")
	hookState := []string{
		filepath.Join(stateDir, termaproject.WorkspacesDir, hash, "store.lock"),
		filepath.Join(stateDir, spool.Dir, "events.jsonl"),
		filepath.Join(stateDir, config.PoliciesDir, "team.json.lock"),
		filepath.Join(stateDir, config.PoliciesDir, hookrun.RefreshedDir, "team"), filepath.Join(stateDir, config.PoliciesDir, hookrun.RefreshedDir, "team.lock"),
		filepath.Join(stateDir, hookrun.PushesDir, rand.Text()+".json"),
	}
	for _, dir := range testApp.hookStateDirs() {
		hookState = append(hookState, filepath.Join(stateDir, dir, hash+".json"), filepath.Join(stateDir, dir, hash+".json.lock"))
	}
	for _, path := range hookState {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WritePolicy(stateDir, config.Policy{Mode: config.ModeGlobal, TeamID: "team", FetchedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	hookState = append(hookState, filepath.Join(stateDir, config.PoliciesDir), filepath.Join(stateDir, hookrun.AgentsDir),
		filepath.Join(stateDir, termaproject.WorkspacesDir), filepath.Join(stateDir, hookrun.PushesDir))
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
	home, _, stateDir, _ := setupEnvironment(t)
	relayDir := filepath.Join(stateDir, claim.DirName)
	writeFiles(t, stateDir, "relay/"+daemon.LockFile)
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
	_, _, stateDir, _ := setupEnvironment(t)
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
	token := "0123456789abcdef0123456789abcdef0123456789abcdef"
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
	home, _, stateDir, _ := setupEnvironment(t)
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
	home, _, stateDir, _ := setupEnvironment(t)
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
		if !strings.Contains(out, "as it is: it does not hold this setup's relay token") {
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
	home, _, stateDir, _ := setupEnvironment(t)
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
// them, and says how to undo them by hand or with the latest terma.
func TestTeardownNamesSettingsItCannotProveAreIts(t *testing.T) {
	_, _, stateDir, _ := setupEnvironment(t)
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
		if want := "Left " + output.TildePath(path) + " as it is: it does not hold this setup's relay token. If terma wrote it, take "; !strings.Contains(out, want) {
			t.Errorf("teardown did not say %q:\n%s", want, out)
		}
	}
	if want := "run `terma setup`, then `terma teardown`"; !strings.Contains(out, want) {
		t.Errorf("teardown did not say %q:\n%s", want, out)
	}
}

// sharedHome sets up every agent twice in one home, as two setups with their own directories
// do, the later one's token in place of the earlier one's. It leaves the earlier one current.
func sharedHome(t *testing.T) (home, stateDir string, tokens []string) {
	t.Helper()
	home, _, _, _ = setupEnvironment(t)
	t.Setenv("GEMINI_CLI_HOME", home)
	t.Setenv("VSCODE_APPDATA", filepath.Join(home, "vscode"))
	t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	if err := os.MkdirAll(filepath.Join(home, "vscode", "Code", "User", "globalStorage", "github.copilot-chat"), 0o700); err != nil {
		t.Fatal(err)
	}
	var dirs [2]string
	for i, digits := range []string{"0123456789abcdef", "fedcba9876543210"} {
		configDir := filepath.Join(home, "setup", digits, "config")
		dirs[i] = filepath.Join(home, "setup", digits, "state")
		useDirs(t, configDir, dirs[i])
		token := strings.Repeat(digits, 3)
		tokens = append(tokens, token)
		writeFiles(t, dirs[i], "relay/token")
		if err := os.WriteFile(claim.TokenPath(dirs[i]), []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, e := range builtin.Agents(configDir).With[agents.RelayExporter]() {
			if _, err := e.ConfigureRelay(t.Context(), agents.RelayConfig{Endpoint: "http://" + claim.DefaultAddr, Token: token, HookCommand: []string{"terma", "hook"}}); err != nil {
				t.Fatalf("configure %s: %v", e.Name(), err)
			}
		}
		installHooks(t, testApp.agents.Names()...)
	}
	useDirs(t, filepath.Join(filepath.Dir(dirs[0]), "config"), dirs[0])
	return home, dirs[0], tokens
}

// Whatever its own token says, a setup's cleanup and teardown leave the files of another one
// that shares the home as they are, hooks included, and print neither one's token.
func TestTeardownLeavesAnotherSetupInTheSameHome(t *testing.T) {
	for _, damage := range []string{"none", "", "e", "damaged"} {
		t.Run("token "+damage, func(t *testing.T) {
			home, stateDir, tokens := sharedHome(t)
			releaseVersion(t)
			if damage != "none" {
				if err := os.WriteFile(claim.TokenPath(stateDir), []byte(damage), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			theirs := func() map[string]string {
				files := snapshot(t, home)
				maps.DeleteFunc(files, func(path, _ string) bool { return strings.HasPrefix(path, filepath.Dir(stateDir)) })
				return files
			}
			before := theirs()
			for _, args := range [][]string{{"update", "--refresh"}, {"teardown", "--yes"}, {"teardown", "--yes", "--sign-out"}} {
				out, err := runTerma(t, args...)
				if err != nil {
					t.Fatalf("%v: %v\n%s", args, err, out)
				}
				for _, token := range tokens {
					if strings.Contains(out, token) {
						t.Errorf("%v printed a relay token:\n%s", args, out)
					}
				}
				after := theirs()
				for path, content := range before {
					if now, ok := after[path]; !ok || now != content {
						t.Errorf("%v changed %s (still there: %v)", args, path, ok)
					}
				}
				if len(after) != len(before) {
					t.Errorf("%v wrote files: %d, were %d", args, len(after), len(before))
				}
			}
			requireOnlyRelayLock(t, stateDir)
		})
	}
}

// A one-character token is in every file, and proves nothing.
func TestTeardownLeavesAHandWrittenFileWithADamagedToken(t *testing.T) {
	home, _, stateDir, _ := setupEnvironment(t)
	writeFiles(t, stateDir, "relay/token")
	mine := filepath.Join(home, ".pi", "agent", "extensions", "terma.ts")
	writeFiles(t, home, ".pi/agent/extensions/terma.ts")
	const content = "export default function example() {}\n"
	for path, data := range map[string]string{claim.TokenPath(stateDir): "e", mine: content} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(mine); string(data) != content {
		t.Errorf("the hand-written extension became %q", data)
	}
}

// Teardown removes from Hermes's and Gemini's folders only what terma wrote there.
func TestTeardownKeepsTheDevelopersFilesInAPluginFolder(t *testing.T) {
	home, _, stateDir, _ := setupEnvironment(t)
	t.Setenv("GEMINI_CLI_HOME", home)
	seedRelayExporters(t, stateDir, "hermes", "gemini")
	mine := []string{".hermes/plugins/terma/notes.md", ".gemini/extensions/terma/GEMINI.md"}
	writeFiles(t, home, append([]string{".hermes/plugins/terma/__pycache__/__init__.cpython-313.pyc"}, mine...)...)
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	var left []string
	for _, dir := range []string{".hermes/plugins/terma", ".gemini/extensions/terma"} {
		for path := range snapshot(t, filepath.Join(home, filepath.FromSlash(dir))) {
			rel, _ := filepath.Rel(home, path)
			left = append(left, filepath.ToSlash(rel))
		}
	}
	slices.Sort(left)
	slices.Sort(mine)
	if !slices.Equal(left, mine) {
		t.Errorf("left %v, want %v", left, mine)
	}
}

// recordChosen records names as the agents setup was run for.
func recordChosen(t *testing.T, configDir string, names ...string) {
	t.Helper()
	if err := config.UpdateProfile(configDir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = names }); err != nil {
		t.Fatal(err)
	}
}

// installHooks writes the machine-wide hooks of names and Copilot's shell function.
func installHooks(t *testing.T, names ...string) {
	t.Helper()
	ignore := func(string) {}
	if err := testApp.globalMode(testApp.agents).Apply(names, ignore, ignore, ignore); err != nil {
		t.Fatal(err)
	}
	if _, err := shellrc.InstallLauncher("copilot"); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		a, ok := testApp.agents.Find[agents.UserHooks](name)
		if !ok {
			continue
		}
		path, err := a.UserHooksPath()
		if err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(path); !strings.Contains(string(data), "hook --user") {
			t.Fatalf("no hooks of terma's in %s:\n%s", path, data)
		}
	}
}

// A collector of the developer's own on this machine is no terma setup: it keeps no agent's
// hooks and is not named, also when the teardown before this one was killed halfway.
func TestTeardownIsNotStoppedByTheDevelopersOwnCollector(t *testing.T) {
	for _, killed := range []bool{false, true} {
		home, configDir, stateDir, _ := setupEnvironment(t)
		t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
		const own = "[otel]\nexporter = { otlp-http = { endpoint = \"http://127.0.0.1:4318/v1/logs\", protocol = \"binary\" } }\n"
		codex := filepath.Join(home, ".codex", "config.toml")
		writeFiles(t, home, ".codex/config.toml")
		if err := os.WriteFile(codex, []byte(own), 0o600); err != nil {
			t.Fatal(err)
		}
		recordChosen(t, configDir, "claude", "copilot")
		seedRelayExporters(t, stateDir, "claude")
		installHooks(t, "claude", "copilot")
		if killed {
			data, _ := os.ReadFile(claim.TokenPath(stateDir))
			e, _ := testApp.agents.Find[agents.RelayExporter]("claude")
			if _, err := e.UnconfigureRelay(t.Context(), strings.TrimSpace(string(data))); err != nil {
				t.Fatal(err)
			}
		}
		out, err := runTerma(t, "teardown", "--yes")
		if err != nil || strings.Contains(out, "Left ") || strings.Contains(out, "What was left") {
			t.Errorf("killed=%v: teardown = %v\n%s", killed, err, out)
		}
		if data, _ := os.ReadFile(codex); string(data) != own {
			t.Errorf("killed=%v: Codex's settings became:\n%s", killed, data)
		}
		for path, content := range snapshot(t, home) {
			if strings.Contains(content, "hook --user") || strings.Contains(content, "launch copilot") {
				t.Errorf("killed=%v: %s still runs terma:\n%s", killed, path, content)
			}
		}
	}
}

// Hooks name no setup, so those of an agent this setup was not run for are another's.
func TestTeardownKeepsTheHooksOfAgentsItWasNotSetUpFor(t *testing.T) {
	home, configDir, stateDir, _ := setupEnvironment(t)
	t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
	recordChosen(t, configDir, "claude")
	seedRelayExporters(t, stateDir, "claude")
	installHooks(t, "copilot")
	before := snapshot(t, filepath.Join(home, ".copilot"))
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if len(before) == 0 || !maps.Equal(before, snapshot(t, filepath.Join(home, ".copilot"))) || !shellrc.LauncherInstalled("copilot") {
		t.Error("teardown took out Copilot's hooks or shell function")
	}
}

// One agent's settings that cannot be read keep no other agent from being restored.
func TestTeardownCarriesOnPastAnUnreadableAgent(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("nothing is unreadable there")
	}
	for _, name := range []string{".pi/agent/.env", ".gemini/settings.json"} {
		home, configDir, stateDir, _ := setupEnvironment(t)
		t.Setenv("GEMINI_CLI_HOME", home)
		recordChosen(t, configDir, "claude")
		seedRelayExporters(t, stateDir, "claude")
		installHooks(t, "claude")
		writeFiles(t, home, name)
		if err := os.Chmod(filepath.Join(home, filepath.FromSlash(name)), 0); err != nil {
			t.Fatal(err)
		}
		out, err := runTerma(t, "teardown", "--yes", "--sign-out")
		if err == nil || !strings.Contains(err.Error(), filepath.Base(name)) {
			t.Errorf("teardown = %v, want an error that names %s\n%s", err, name, out)
		}
		if data, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json")); strings.Contains(string(data), "OTEL_") || strings.Contains(string(data), "hook --user") {
			t.Errorf("Claude Code's settings were not restored:\n%s", data)
		}
		if token, _ := daemon.RetiredToken(stateDir); token == "" {
			t.Error("the token the next teardown needs is gone")
		}
	}
}

// With this setup's token and no record of what was there before, teardown can restore
// nothing, and says so.
func TestTeardownNamesSettingsWithoutARecord(t *testing.T) {
	home, configDir, stateDir, _ := setupEnvironment(t)
	seedRelayExporters(t, stateDir, "claude", "codex", "omp")
	if err := os.RemoveAll(filepath.Join(configDir, config.SetupDir)); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".claude/settings.json", ".codex/config.toml", ".pi/agent/.env"} {
		path := output.TildePath(filepath.Join(home, filepath.FromSlash(name)))
		if !strings.Contains(out, "Left "+path+" as it is: it still sends to this setup's relay") {
			t.Errorf("teardown did not name %s:\n%s", path, out)
		}
	}
}

// What Hermes prints can quote a key of the developer's.
func TestTeardownDoesNotPrintWhatHermesSays(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	home, _, stateDir, _ := setupEnvironment(t)
	seedRelayExporters(t, stateDir, "hermes")
	bin := filepath.Join(home, "bin", "hermes")
	writeFiles(t, home, "bin/hermes")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho a-secret >&2\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(bin))
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "a-secret") || !strings.Contains(out, "exit status 3") || !strings.Contains(out, "To finish, run `hermes plugins disable terma`") {
		t.Errorf("teardown said:\n%s", out)
	}
}

// Teardown restores no exporter setting changed since setup, and names each one.
func TestTeardownNamesTheSettingsItLeft(t *testing.T) {
	_, _, stateDir, _ := setupEnvironment(t)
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

// Where 0.3.x was not set up, the agents and the relay service can be a newer setup's, and no
// lock keeps the two apart.
func TestNothingChangesWhereNothingWasSetUp(t *testing.T) {
	home, _, stateDir, _ := setupEnvironment(t)
	t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
	installHooks(t, "claude", "copilot")
	prev := testApp.removeRelayService
	t.Cleanup(func() { testApp.removeRelayService = prev })
	testApp.removeRelayService = func(context.Context, string) (bool, error) {
		t.Error("the relay service was removed")
		return true, nil
	}
	before := snapshot(t, home)
	for _, args := range [][]string{{"teardown", "--yes"}, {"teardown", "--yes", "--sign-out"}, {"relay", "daemon", "remove"}} {
		out, err := runTerma(t, args...)
		if err != nil || strings.Contains(out, "torn down") {
			t.Errorf("%v = %v\n%s", args, err, out)
		}
		if args[0] == "teardown" && !strings.Contains(out, "is not set up in "+output.TildePath(stateDir)) {
			t.Errorf("%v does not say where it looked:\n%s", args, out)
		}
		if after := snapshot(t, home); !maps.Equal(before, after) {
			t.Errorf("%v changed the agents' files", args)
		}
	}
	if _, err := os.Stat(claim.Dir(stateDir)); !os.IsNotExist(err) {
		t.Errorf("the relay's folder was created: %v", err)
	}
}

// The Copilot CLI's hooks and shell function name no setup and no VS Code settings speak for
// them: another setup's exporter in this home keeps them.
func TestTeardownKeepsTheCopilotCLIOfAnotherSetup(t *testing.T) {
	for _, args := range [][]string{{"update", "--refresh"}, {"doctor"}, {"teardown", "--yes"}} {
		home, configDir, stateDir, _ := setupEnvironment(t)
		t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
		releaseVersion(t)
		recordChosen(t, configDir, "claude", "copilot")
		seedRelayExporters(t, stateDir, "claude")
		// The other setup's token, in place of this one's.
		cfg := agents.RelayConfig{Endpoint: "http://127.0.0.1:4319", Token: strings.Repeat("fedcba9876543210", 3), HookCommand: []string{"terma", "hook"}}
		for _, e := range builtin.Agents(t.TempDir()).With[agents.RelayExporter]() {
			if e.Name() == "claude" {
				if _, err := e.ConfigureRelay(t.Context(), cfg); err != nil {
					t.Fatal(err)
				}
			}
		}
		installHooks(t, "claude", "copilot")
		before := snapshot(t, filepath.Join(home, ".copilot"))
		claude := filepath.Join(home, ".claude", "settings.json")
		settings, _ := os.ReadFile(claude)
		out, err := runTerma(t, args...)
		if _, ok := exitCodeOf(err); err != nil && !ok {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		if after, _ := os.ReadFile(claude); string(after) != string(settings) {
			t.Errorf("%v changed Claude Code's settings", args)
		}
		if len(before) == 0 || !maps.Equal(before, snapshot(t, filepath.Join(home, ".copilot"))) || !shellrc.LauncherInstalled("copilot") {
			t.Errorf("%v took out the other setup's Copilot hooks or shell function", args)
		}
	}
}

// A token read through a link is another setup's, or can be, and proves nothing.
func TestALinkedTokenProvesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	for _, name := range []string{"relay/token", daemon.RetiredTokenFile} {
		for _, args := range [][]string{{"doctor"}, {"update", "--refresh"}, {"teardown", "--yes"}} {
			t.Run(name+" "+args[0], func(t *testing.T) {
				home, stateDir, tokens := sharedHome(t)
				releaseVersion(t)
				theirState := filepath.Join(home, "setup", "fedcba9876543210", "state")
				link, target := filepath.Join(stateDir, filepath.FromSlash(name)), claim.TokenPath(theirState)
				if err := os.Remove(claim.TokenPath(stateDir)); err != nil {
					t.Fatal(err)
				}
				if name == daemon.RetiredTokenFile {
					target = filepath.Join(theirState, "kept.json")
					if err := os.WriteFile(target, []byte(`{"token":"`+tokens[1]+`"}`), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
				before := snapshot(t, home)
				out, err := runTerma(t, args...)
				if err == nil || !strings.Contains(out+err.Error(), filepath.Base(link)+" is a link") {
					t.Errorf("%v = %v, want the link named\n%s", args, err, out)
				}
				if strings.Contains(out, tokens[1]) {
					t.Errorf("%v printed the token", args)
				}
				after := snapshot(t, home)
				for path, content := range before {
					if after[path] != content {
						t.Errorf("%v changed %s", args, path)
					}
				}
			})
		}
	}
}

// Setup's records behind a link are another setup's to change.
func TestTeardownRefusesLinkedRecords(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	home, configDir, stateDir, _ := setupEnvironment(t)
	seedRelayExporters(t, stateDir, "claude")
	records, theirs := filepath.Join(configDir, "setup"), filepath.Join(home, "theirs")
	if err := errors.Join(os.Rename(records, theirs), os.Symlink(theirs, records)); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, theirs)
	if out, err := runTerma(t, "teardown", "--yes"); err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Errorf("teardown = %v\n%s", err, out)
	}
	if !maps.Equal(before, snapshot(t, theirs)) {
		t.Error("teardown changed the records behind the link")
	}
}
