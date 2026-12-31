package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func setUpWithCodexHome(t *testing.T) (codexConfig, mine string) {
	t.Helper()
	return setUpWithCodexHomeAt(t, newFakeAuth(t))
}

func setUpWithCodexHomeAt(t *testing.T, gateway *fakeAuth) (codexConfig, mine string) {
	t.Helper()
	setupMachine(t, gateway)
	cx := t.TempDir()
	codexConfig, mine = filepath.Join(cx, "config.toml"), "model = \"gpt-5\"\n"
	if err := os.WriteFile(codexConfig, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", cx)
	if out, err := runTerma(t, "setup", "--harness", "codex,claude"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); !strings.Contains(string(data), "127.0.0.1") {
		t.Fatalf("setup did not point Codex at the relay:\n%s", data)
	}
	if data, _ := os.ReadFile(filepath.Join(cx, "hooks.json")); !strings.Contains(string(data), "codex-") {
		t.Fatalf("setup wrote no Codex hooks:\n%s", data)
	}
	return codexConfig, mine
}

func recordsFile() string { return filepath.Join(testApp.stateDir, config.RecordsDirFile) }

func TestTeardownRestoresAFolderOnlySetupKnew(t *testing.T) {
	codexConfig, mine := setUpWithCodexHome(t)
	other := t.TempDir()
	t.Setenv("CODEX_HOME", other)
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); string(data) != mine {
		t.Errorf("Codex's config was not restored:\n%s\n%s", data, out)
	}
	if data, _ := os.ReadFile(filepath.Join(filepath.Dir(codexConfig), "hooks.json")); strings.Contains(string(data), "terma") {
		t.Errorf("Codex's hooks still call terma:\n%s", data)
	}
	if got := os.Getenv("CODEX_HOME"); got != other {
		t.Errorf("teardown left CODEX_HOME=%q", got)
	}
	if _, err := os.Stat(filepath.Join(testApp.dir, config.SetupDir)); !os.IsNotExist(err) {
		t.Errorf("teardown left its setup folder: %v", err)
	}
}

func TestTeardownFindsWhatSetupRecordedUnderAnotherConfigFolder(t *testing.T) {
	for name, move := range map[string]func(t *testing.T){
		"the same agent folder":    func(*testing.T) {},
		"another agent folder too": func(t *testing.T) { t.Setenv("CODEX_HOME", t.TempDir()) },
	} {
		t.Run(name, func(t *testing.T) { teardownFromAnotherConfigFolder(t, move) })
	}
}

func teardownFromAnotherConfigFolder(t *testing.T, move func(t *testing.T)) {
	codexConfig, mine := setUpWithCodexHome(t)
	before := testApp.dir
	move(t)
	testApp.configure(t.TempDir(), testApp.stateDir)
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); string(data) != mine {
		t.Errorf("Codex's config was not restored:\n%s\n%s", data, out)
	}
	if _, err := os.Stat(filepath.Join(before, config.SetupDir)); !os.IsNotExist(err) {
		t.Errorf("teardown left the setup folder: %v", err)
	}
	if _, err := os.Stat(recordsFile()); !os.IsNotExist(err) {
		t.Errorf("teardown left its record: %v", err)
	}
}

func TestTeardownUndoesSetupsUnderTwoConfigFolders(t *testing.T) {
	type step struct {
		folder  int
		agents  string
		address string
	}
	for name, steps := range map[string][]step{
		"the relay moved":                   {{1, "codex,claude", "127.0.0.1:43999"}},
		"then the first for another agent":  {{1, "codex,claude", "127.0.0.1:43999"}, {0, "claude", ""}},
		"then the first for the same agent": {{1, "codex", "127.0.0.1:43999"}, {0, "codex", ""}},
		"the relay moved every time":        {{1, "codex", "127.0.0.1:43999"}, {2, "codex", "127.0.0.1:43998"}, {0, "codex", "127.0.0.1:43997"}},
		"the second without the agent":      {{1, "claude", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			gateway := newFakeAuth(t)
			codexConfig, _ := setUpWithCodexHomeAt(t, gateway)
			mine := "model = \"gpt-5\"\n\n[otel]\nenvironment = \"mine\"\n"
			if out, err := runTerma(t, "teardown", "--yes"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if err := os.WriteFile(codexConfig, []byte(mine), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := runTerma(t, "setup", "--harness", "codex,claude"); err != nil {
				t.Fatalf("first setup: %v\n%s", err, out)
			}
			folders := []string{testApp.dir, t.TempDir(), t.TempDir()}
			for _, s := range steps {
				testApp.configure(folders[s.folder], testApp.stateDir)
				if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
					t.Fatal(err)
				}
				if s.address != "" {
					if err := testApp.moveRelay(s.address); err != nil {
						t.Fatal(err)
					}
				}
				if out, err := runTerma(t, "setup", "--harness", s.agents); err != nil {
					t.Fatalf("setup %+v: %v\n%s", s, err, out)
				}
				if testApp.recordsDir != folders[0] {
					t.Fatalf("setup %+v keeps its records in %s", s, testApp.recordsDir)
				}
			}
			testApp.configure(t.TempDir(), testApp.stateDir)
			out, err := runTerma(t, "teardown", "--yes")
			if err != nil {
				t.Fatalf("teardown: %v\n%s", err, out)
			}
			if data, _ := os.ReadFile(codexConfig); string(data) != mine {
				t.Errorf("Codex's config was not restored:\n%s\n%s", data, out)
			}
		})
	}
}

func TestTeardownStopsWhenItCannotReadWhatSetupRecorded(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, setupDir string) (repair func() error){
		"a damaged record": func(t *testing.T, setupDir string) func() error {
			good, err := os.ReadFile(recordsFile())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(recordsFile(), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func() error { return os.WriteFile(recordsFile(), good, 0o600) }
		},
		"a damaged record of the agents' folders": func(t *testing.T, setupDir string) func() error {
			path := filepath.Join(setupDir, agentHomesFile)
			good, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func() error { return os.WriteFile(path, good, 0o600) }
		},
		"an empty record of the agents' folders": func(t *testing.T, setupDir string) func() error {
			path := filepath.Join(setupDir, agentHomesFile)
			good, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func() error { return os.WriteFile(path, good, 0o600) }
		},
		"a folder that is away": func(t *testing.T, setupDir string) func() error {
			dir := filepath.Dir(setupDir)
			if err := os.Rename(dir, dir+".away"); err != nil {
				t.Fatal(err)
			}
			return func() error { return os.Rename(dir+".away", dir) }
		},
		"a folder that cannot be opened": func(t *testing.T, setupDir string) func() error {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				t.Skip("the folder stays readable here")
			}
			dir := filepath.Dir(setupDir)
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			return func() error { return os.Chmod(dir, 0o700) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			codexConfig, mine := setUpWithCodexHome(t)
			repair := damage(t, filepath.Join(testApp.dir, config.SetupDir))
			testApp.configure(t.TempDir(), testApp.stateDir)
			before, _ := os.ReadFile(recordsFile())
			out, err := runTerma(t, "teardown", "--yes")
			if err == nil || !strings.Contains(err.Error(), "nothing was torn down") {
				t.Fatalf("teardown = %v:\n%s", err, out)
			}
			if after, _ := os.ReadFile(recordsFile()); string(after) != string(before) {
				t.Errorf("the record was changed to %q", after)
			}
			if !claim.Enabled(testApp.stateDir) {
				t.Error("the relay was retired while agents still use it")
			}
			if out, err := runTerma(t, "setup", "--harness", "claude"); err == nil {
				t.Errorf("a setup went on without the record:\n%s", out)
			}
			if after, _ := os.ReadFile(recordsFile()); string(after) != string(before) {
				t.Errorf("setup changed the record to %q", after)
			}
			if err := repair(); err != nil {
				t.Fatal(err)
			}
			testApp.configure(testApp.dir, testApp.stateDir)
			if out, err := runTerma(t, "teardown", "--yes"); err != nil {
				t.Fatalf("second teardown: %v\n%s", err, out)
			}
			if data, _ := os.ReadFile(codexConfig); string(data) != mine {
				t.Errorf("Codex's config was not restored:\n%s", data)
			}
		})
	}
}

func TestTeardownNamesAFolderAnOlderSetupDidNotRecord(t *testing.T) {
	codexConfig, mine := setUpWithCodexHome(t)
	for _, path := range []string{testApp.agentHomesPath(), recordsFile()} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	cx := os.Getenv("CODEX_HOME")
	t.Setenv("CODEX_HOME", t.TempDir())
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if !strings.Contains(out, codexConfig) || !strings.Contains(out, "with CODEX_HOME set") {
		t.Fatalf("teardown did not name %s:\n%s", codexConfig, out)
	}
	t.Setenv("CODEX_HOME", cx)
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("second teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); string(data) != mine {
		t.Errorf("following the advice did not restore Codex:\n%s", data)
	}
}

func TestEveryRecordedFolderIsRestored(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	root := t.TempDir()
	set := func(name string) {
		t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(root, name, "pi"))
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, name, "xdg"))
		t.Setenv("GROK_HOME", filepath.Join(root, name, "grok"))
		t.Setenv("COPILOT_HOME", filepath.Join(root, name, "copilot"))
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, name, "claude"))
	}
	t.Setenv("PATH", t.TempDir())
	set("one")
	if out, err := runTerma(t, "setup", "--harness", "claude,opencode,pi,copilot,grok,muse"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	naming := func() (left []string) {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if data, _ := os.ReadFile(path); strings.Contains(string(data), "hook") {
					left = append(left, path)
				}
			}
			return nil
		})
		return left
	}
	if got := naming(); len(got) < 5 {
		t.Fatalf("setup wrote only %v", got)
	}
	set("two")
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if left := naming(); len(left) > 0 {
		t.Errorf("teardown left terma in %v", left)
	}
}

func TestTeardownKeepsVSCodesOwnTelemetryFromASetupUnderAnotherConfigFolder(t *testing.T) {
	gateway := newFakeAuth(t)
	setupMachine(t, gateway)
	base := t.TempDir()
	t.Setenv("VSCODE_APPDATA", base)
	user := filepath.Join(base, "Code", "User")
	if err := os.MkdirAll(filepath.Join(user, "globalStorage", "github.copilot-chat"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(user, "settings.json")
	const mine = "{\n  \"chat.agentHost.otel.enabled\": true,\n  \"chat.agentHost.otel.otlpEndpoint\": \"https://otel.example.com\"\n}\n"
	if err := os.WriteFile(settings, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "setup", "--harness", "copilot"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(settings); !strings.Contains(string(data), "127.0.0.1") {
		t.Fatalf("setup did not point VS Code at the relay:\n%s", data)
	}
	testApp.configure(t.TempDir(), testApp.stateDir)
	if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "setup", "--harness", "claude"); err != nil {
		t.Fatalf("second setup: %v\n%s", err, out)
	}
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(settings); strings.Contains(string(data), "127.0.0.1") || !strings.Contains(string(data), "https://otel.example.com") {
		t.Errorf("VS Code's own telemetry was lost:\n%s", data)
	}
}

func TestARelativeConfigFolderCanBeTornDown(t *testing.T) {
	gateway := newFakeAuth(t)
	codexConfig, mine := setUpWithCodexHomeAt(t, gateway)
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Chdir(t.TempDir())
	testApp.configure("terma-config", testApp.stateDir)
	if err := saveSignIn(testApp.dir, storedSession(gateway)); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	testApp.configure("terma-config", testApp.stateDir)
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); string(data) != mine {
		t.Errorf("Codex's config was not restored:\n%s", data)
	}
}

func TestASetupThatWaitedUsesTheRecordTheOtherOneMade(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	first := t.TempDir()
	theirs := map[string]string{"CODEX_HOME": t.TempDir()}
	if err := config.WriteJSON(filepath.Join(first, config.SetupDir, agentHomesFile), agentHomes{Homes: []map[string]string{theirs}}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveRecordsDir(first, testApp.stateDir); err != nil {
		t.Fatal(err)
	}
	if testApp.recordsDir == first {
		t.Fatal("the second setup already knew the record")
	}
	if err := testApp.connectMachineRelay(t.Context(), []string{"codex"}, "off", false, relayReport{
		ok: func(string, string) {}, warn: func(string, string) {}, then: func(string) {},
	}); err != nil {
		t.Fatal(err)
	}
	if testApp.recordsDir != first {
		t.Fatalf("the second setup keeps its own record in %s", testApp.recordsDir)
	}
	if homes, err := testApp.recordedAgentHomes(); err != nil || len(homes) != 2 {
		t.Errorf("the shared record holds %v, %v", homes, err)
	}
}

func TestTeardownStopsWhenItsOwnSetupFolderIsGone(t *testing.T) {
	for name, gone := range map[string]string{"the folder": "", "the record in it": agentHomesFile} {
		t.Run(name, func(t *testing.T) {
			codexConfig, mine := setUpWithCodexHome(t)
			path := filepath.Join(testApp.dir, config.SetupDir, gone)
			if err := os.Rename(path, path+".away"); err != nil {
				t.Fatal(err)
			}
			if out, err := runTerma(t, "teardown", "--yes"); err == nil || !strings.Contains(err.Error(), "nothing was torn down") {
				t.Fatalf("teardown = %v:\n%s", err, out)
			}
			if !claim.Enabled(testApp.stateDir) {
				t.Error("the relay was retired while Codex still uses it")
			}
			if err := os.Rename(path+".away", path); err != nil {
				t.Fatal(err)
			}
			if out, err := runTerma(t, "teardown", "--yes"); err != nil {
				t.Fatalf("second teardown: %v\n%s", err, out)
			}
			if data, _ := os.ReadFile(codexConfig); string(data) != mine {
				t.Errorf("Codex's config was not restored:\n%s", data)
			}
		})
	}
}

func TestTeardownRestoresAnAgentFolderSetUpThroughALink(t *testing.T) {
	type step struct {
		folder  int
		agents  string
		address string
	}
	const link, folder = 0, 1
	const both = "claude,codex"
	for name, setups := range map[string][]step{
		"set up through the link":          {{link, both, ""}},
		"set up through both":              {{link, both, ""}, {folder, both, ""}},
		"set up the other way round":       {{folder, both, ""}, {link, both, ""}},
		"another agent through the link":   {{link, "codex", ""}, {folder, "claude,codex", ""}},
		"the relay moved through the link": {{folder, both, ""}, {link, both, ""}, {folder, both, "127.0.0.1:43999"}, {link, both, "127.0.0.1:43998"}},
	} {
		for from, tornDown := range map[string]int{"torn down through the link": link, "torn down in the folder": folder} {
			t.Run(name+", "+from, func(t *testing.T) {
				setupMachine(t, newFakeAuth(t))
				type place struct{ claude, codex string }
				target := place{t.TempDir(), t.TempDir()}
				linked := place{filepath.Join(t.TempDir(), "claude"), filepath.Join(t.TempDir(), "codex")}
				for from, to := range map[string]string{linked.claude: target.claude, linked.codex: target.codex} {
					if err := os.Symlink(to, from); err != nil {
						t.Skipf("no symlinks here: %v", err)
					}
				}
				use := func(i int) {
					p := []place{linked, target}[i]
					t.Setenv("CLAUDE_CONFIG_DIR", p.claude)
					t.Setenv("CODEX_HOME", p.codex)
				}
				put(t, filepath.Join(target.claude, "settings.json"), `{"statusLine":{"type":"command","command":"my-status"}}`)
				const mine = "model = \"gpt-5\"\n\n[otel]\nenvironment = \"mine\"\n"
				put(t, filepath.Join(target.codex, "config.toml"), mine)
				for _, s := range setups {
					use(s.folder)
					if s.address != "" {
						if err := testApp.moveRelay(s.address); err != nil {
							t.Fatal(err)
						}
					}
					if out, err := runTerma(t, "setup", "--harness", s.agents); err != nil {
						t.Fatalf("setup: %v\n%s", err, out)
					}
				}
				use(tornDown)
				out, err := runTerma(t, "teardown", "--yes")
				if err != nil {
					t.Fatalf("teardown: %v\n%s", err, out)
				}
				data, _ := os.ReadFile(filepath.Join(target.claude, "settings.json"))
				if !strings.Contains(string(data), `"my-status"`) || strings.Contains(string(data), "terma") {
					t.Errorf("Claude's own status line was not restored:\n%s", data)
				}
				if data, _ := os.ReadFile(filepath.Join(target.codex, "config.toml")); string(data) != mine {
					t.Errorf("Codex's config was not restored:\n%s", data)
				}
				if left, _ := os.ReadDir(filepath.Join(testApp.dir, config.SetupDir)); len(left) > 0 {
					t.Errorf("teardown left records: %v", left)
				}
			})
		}
	}
}

func TestADamagedRecordCanBeMovedAside(t *testing.T) {
	codexConfig, mine := setUpWithCodexHome(t)
	put(t, testApp.agentHomesPath(), "{")
	_, err := runTerma(t, "teardown", "--yes")
	if err == nil {
		t.Fatal("teardown went on without the record")
	}
	for _, path := range []string{recordsFile(), testApp.agentHomesPath()} {
		if !strings.Contains(err.Error(), output.TildePath(path)) {
			t.Errorf("the error does not name %s: %v", path, err)
		}
		if err := os.Rename(path, path+".aside"); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown after the advice: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); string(data) != mine {
		t.Errorf("Codex's config was not restored:\n%s", data)
	}
}

func TestTheRecordOutlivesARelayServiceThatCannotBeRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Windows service is removed another way")
	}
	bin := t.TempDir()
	for _, name := range []string{"launchctl", "systemctl"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	setUpWithCodexHome(t)
	service, err := daemon.Service(testApp.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	unit, err := service.Path()
	if err != nil {
		t.Fatal(err)
	}
	if home, _ := os.UserHomeDir(); !strings.HasPrefix(home, os.TempDir()) {
		t.Fatalf("this test runs outside a sandbox: HOME=%s", home)
	}
	stuck := filepath.Join(unit, "stuck")
	if err := os.MkdirAll(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(unit) })
	if out, err := runTerma(t, "teardown", "--yes"); err == nil || !strings.Contains(err.Error(), "remove the relay service") {
		t.Fatalf("teardown = %v:\n%s", err, out)
	}
	for _, path := range []string{recordsFile(), testApp.agentHomesPath()} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("a retry cannot find what setup recorded: %v", err)
		}
	}
	if err := os.Remove(stuck); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("second teardown: %v\n%s", err, out)
	}
	if _, err := os.Stat(recordsFile()); !os.IsNotExist(err) {
		t.Errorf("teardown left its record: %v", err)
	}
}
