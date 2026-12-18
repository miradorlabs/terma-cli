//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func unprivilegedOnly(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
}

func storeLink(t *testing.T, path string, data []byte) string {
	t.Helper()
	store := filepath.Join(t.TempDir(), "nix", "store", "abc-home-manager-files")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(store, filepath.Base(path))
	if err := os.WriteFile(target, data, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(store, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(store, 0o755) })
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(path)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	return target
}

func requireUnchanged(t *testing.T, link, target string, want []byte) {
	t.Helper()
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is no longer a symlink", link)
	}
	if got, _ := os.ReadFile(target); string(got) != string(want) {
		t.Fatalf("%s changed:\n%s", target, got)
	}
}

func TestSetupFinishesPastAReadOnlyAgentConfig(t *testing.T) {
	unprivilegedOnly(t)
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	signInTo(t, gateway, orgA())
	claudeSettings := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json")
	frozen := []byte("{\n  \"theme\": \"dark\"\n}\n")
	target := storeLink(t, claudeSettings, frozen)

	out, err := runTerma(t, "setup", "--harness", "codex,claude")
	if err != nil {
		t.Fatalf("setup with a read-only Claude config: %v\n%s", err, out)
	}
	if !strings.Contains(out, "read-only") || !strings.Contains(out, "settings.json") || !strings.Contains(out, "Almost done") {
		t.Fatalf("setup did not name the read-only file:\n%s", out)
	}
	if !strings.Contains(out, "`terma setup --print-config --harness claude") {
		t.Fatalf("setup did not point the read-only Claude settings at --print-config:\n%s", out)
	}
	requireUnchanged(t, claudeSettings, target, frozen)
	data, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil || !strings.Contains(string(data), "127.0.0.1:43180") {
		t.Fatalf("Codex was not pointed at the relay past Claude's read-only file: %v\n%s", err, data)
	}
	if !claim.Enabled(testApp.stateDir) {
		t.Fatal("setup did not start the relay's claim")
	}
}

func TestTeardownRetiresTheTokenPastAReadOnlyConfig(t *testing.T) {
	unprivilegedOnly(t)
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	signInTo(t, gateway, orgA())
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	hooks := filepath.Join(codexHome, "hooks.json")
	installed, err := os.ReadFile(hooks)
	if err != nil || !strings.Contains(string(installed), "hook --user") {
		t.Fatalf("setup wrote no Codex hooks: %v\n%s", err, installed)
	}
	target := storeLink(t, hooks, installed)

	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown with read-only Codex hooks: %v\n%s", err, out)
	}
	if !strings.Contains(out, "read-only") || !strings.Contains(out, "hooks.json") || !strings.Contains(out, "`terma teardown`") {
		t.Fatalf("teardown did not name the read-only file:\n%s", out)
	}
	requireUnchanged(t, hooks, target, installed)
	if claim.Enabled(testApp.stateDir) {
		t.Fatal("teardown kept the relay's token")
	}
	if _, err := os.Stat(claim.Dir(testApp.stateDir)); !os.IsNotExist(err) {
		t.Fatalf("teardown left the relay's state: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if strings.Contains(string(data), "127.0.0.1:43180") || strings.Contains(string(data), "trusted_hash") {
		t.Fatalf("teardown left terma's settings in the writable Codex config:\n%s", data)
	}
}

func TestRefreshNeverReapprovesWithdrawnCodexHooks(t *testing.T) {
	unprivilegedOnly(t)
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	signInTo(t, gateway, orgA())
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	configPath := filepath.Join(codexHome, "config.toml")
	hooks := filepath.Join(codexHome, "hooks.json")
	installed, err := os.ReadFile(hooks)
	if err != nil {
		t.Fatal(err)
	}
	approved, _ := os.ReadFile(configPath)
	if !strings.Contains(string(approved), "trusted_hash") {
		t.Fatalf("setup approved no hooks:\n%s", approved)
	}
	var kept []string
	skip := false
	for line := range strings.SplitSeq(string(approved), "\n") {
		if strings.HasPrefix(line, "[") {
			skip = strings.Contains(line, "hooks.state") && strings.Contains(line, "hooks.json")
		}
		if !skip {
			kept = append(kept, line)
		}
	}
	if err := os.WriteFile(configPath, []byte(strings.Join(kept, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(testApp.dir, config.SetupDir, "codex-hook-trust.json"))
	storeLink(t, hooks, installed)

	out, err := runTerma(t, "update", "--refresh")
	if err != nil {
		t.Fatalf("refresh: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(configPath); strings.Contains(string(data), "trusted_hash") {
		t.Fatalf("refresh approved hooks terma no longer holds approvals for:\n%s", data)
	}
}

func TestRefreshWarnsAndFinishesPastAReadOnlyConfig(t *testing.T) {
	unprivilegedOnly(t)
	useConfigDir(t, t.TempDir())
	sandboxMachine(t)
	t.Chdir(t.TempDir())
	path := plantStaleStatusLine(t)
	stale, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	target := storeLink(t, path, stale)

	markReady(t, testApp.stateDir)
	out, err := runTerma(t, "update", "--refresh")
	if err != nil {
		t.Fatalf("refresh with a read-only status line: %v\n%s", err, out)
	}
	if !strings.Contains(out, "read-only") || strings.Contains(out, "Nothing to refresh") {
		t.Fatalf("refresh did not name the read-only file:\n%s", out)
	}
	requireUnchanged(t, path, target, stale)
	if selfupdate.NeedsRefresh(testApp.stateDir, testApp.version) {
		t.Fatal("a refresh that only met read-only files was not recorded")
	}
}

func TestSetupFailsWhenTermasOwnStateCannotBeWritten(t *testing.T) {
	unprivilegedOnly(t)
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	signInTo(t, gateway, orgA())
	setupDir := filepath.Join(testApp.dir, config.SetupDir)
	if err := os.MkdirAll(setupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, lock := range []string{"claude-statusline.json.lock", "codex-hook-trust.json.lock", "codex-notify.json.lock"} {
		if err := os.WriteFile(filepath.Join(setupDir, lock), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(setupDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(setupDir, 0o700) })

	out, err := runTerma(t, "setup", "--harness", "claude")
	if err == nil || strings.Contains(err.Error(), "read-only") {
		t.Fatalf("setup with terma's own records unwritable = %v\n%s", err, out)
	}
}

func TestSetupKeepsAnUnsupportedStatusLineANote(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	signInTo(t, gateway, orgA())
	settings := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json")
	if err := os.WriteFile(settings, []byte(`{"statusLine":{"type":"static","text":"hi"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runTerma(t, "setup", "--harness", "claude")
	if err != nil {
		t.Fatalf("setup with an unsupported status line: %v\n%s", err, out)
	}
	if !strings.Contains(out, "is not one Terma can wrap") {
		t.Fatalf("setup did not say why the status line was left:\n%s", out)
	}
}

func TestRelaySetupFinishesPastAReadOnlyAgentConfig(t *testing.T) {
	unprivilegedOnly(t)
	useConfigDir(t, t.TempDir())
	sandboxMachine(t)
	t.Chdir(t.TempDir())
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	claudeSettings := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json")
	frozen := []byte("{}\n")
	target := storeLink(t, claudeSettings, frozen)

	markReady(t, testApp.stateDir)
	out, err := runTerma(t, "relay", "setup", "--harness", "claude,codex", "--no-start")
	if err != nil {
		t.Fatalf("relay setup with a read-only Claude config: %v\n%s", err, out)
	}
	if !strings.Contains(out, "read-only") || !strings.Contains(out, "Codex exports to the relay") {
		t.Fatalf("relay setup output:\n%s", out)
	}
	requireUnchanged(t, claudeSettings, target, frozen)
	if out, err := runTerma(t, "relay", "setup", "--addr", "0.0.0.0:43180", "--no-start"); err == nil {
		t.Fatalf("relay setup accepted a non-loopback address:\n%s", out)
	}
}

func TestASecondTeardownFinishesWhatAReadOnlyFileHeldBack(t *testing.T) {
	unprivilegedOnly(t)
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	signInTo(t, gateway, orgA())
	markReady(t, testApp.stateDir)
	if out, err := runTerma(t, "relay", "setup", "--harness", "claude", "--no-start"); err != nil {
		t.Fatalf("relay setup: %v\n%s", err, out)
	}
	settings := filepath.Join(claudeDir, "settings.json")
	pointed, err := os.ReadFile(settings)
	if err != nil || !strings.Contains(string(pointed), "OTEL_EXPORTER_OTLP_ENDPOINT") {
		t.Fatalf("Claude was not pointed at the relay: %v\n%s", err, pointed)
	}
	storeLink(t, settings, pointed)
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil || strings.Count(out, "settings.json as it is") != 1 || !strings.Contains(out, "1 read-only file(s)") {
		t.Fatalf("first teardown: %v\n%s", err, out)
	}
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, pointed, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("second teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(settings); strings.Contains(string(data), "OTEL_EXPORTER_OTLP_ENDPOINT") {
		t.Fatalf("the second teardown left terma's telemetry settings:\n%s", data)
	}
	if claim.Enabled(testApp.stateDir) {
		t.Fatal("the relay's token came back")
	}
}
