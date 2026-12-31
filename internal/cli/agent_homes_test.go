package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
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
	if _, err := os.Stat(testApp.setupDirsPath()); !os.IsNotExist(err) {
		t.Errorf("teardown left its record: %v", err)
	}
}

func TestTeardownUndoesSetupsUnderTwoConfigFoldersNewestFirst(t *testing.T) {
	gateway := newFakeAuth(t)
	codexConfig, mine := setUpWithCodexHomeAt(t, gateway)
	first := testApp.dir
	second := t.TempDir()
	testApp.configure(second, testApp.stateDir)
	if err := saveSignIn(second, storedSession(gateway)); err != nil {
		t.Fatal(err)
	}
	if err := testApp.moveRelay("127.0.0.1:43999"); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex,claude"); err != nil {
		t.Fatalf("second setup: %v\n%s", err, out)
	}
	if got, _ := testApp.recordedSetupDirs(); !slices.Equal(got, []string{first, second}) {
		t.Fatalf("recorded %v", got)
	}
	testApp.configure(t.TempDir(), testApp.stateDir)
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); string(data) != mine {
		t.Errorf("Codex's config was not restored:\n%s\n%s", data, out)
	}
}

func TestTeardownStopsWhenItCannotReadWhatSetupRecorded(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, setupDir string) (repair func() error){
		"a damaged record": func(t *testing.T, setupDir string) func() error {
			good, err := os.ReadFile(testApp.setupDirsPath())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(testApp.setupDirsPath(), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func() error { return os.WriteFile(testApp.setupDirsPath(), good, 0o600) }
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
			before, _ := os.ReadFile(testApp.setupDirsPath())
			out, err := runTerma(t, "teardown", "--yes")
			if err == nil || !strings.Contains(err.Error(), "restore is incomplete") {
				t.Fatalf("teardown = %v:\n%s", err, out)
			}
			if after, _ := os.ReadFile(testApp.setupDirsPath()); string(after) != string(before) {
				t.Errorf("the record was changed to %q", after)
			}
			if !claim.Enabled(testApp.stateDir) {
				t.Error("the relay was retired while agents still use it")
			}
			if err := testApp.recordSetupDir(); name == "a damaged record" && err == nil {
				t.Error("a setup would replace the damaged record")
			}
			if err := repair(); err != nil {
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

func TestTeardownUndoesASetupRepeatedUnderTheFirstConfigFolder(t *testing.T) {
	gateway := newFakeAuth(t)
	codexConfig, mine := setUpWithCodexHomeAt(t, gateway)
	first, second := testApp.dir, t.TempDir()
	testApp.configure(second, testApp.stateDir)
	if err := saveSignIn(second, storedSession(gateway)); err != nil {
		t.Fatal(err)
	}
	if err := testApp.moveRelay("127.0.0.1:43999"); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex,claude"); err != nil {
		t.Fatalf("second setup: %v\n%s", err, out)
	}
	testApp.configure(first, testApp.stateDir)
	if out, err := runTerma(t, "setup", "--harness", "claude"); err != nil {
		t.Fatalf("third setup: %v\n%s", err, out)
	}
	out, err := runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if data, _ := os.ReadFile(codexConfig); string(data) != mine {
		t.Errorf("Codex's config was not restored:\n%s\n%s", data, out)
	}
}

func TestTeardownNamesAFolderAnOlderSetupDidNotRecord(t *testing.T) {
	for name, damage := range map[string]func(path string) error{
		"no record":      os.Remove,
		"damaged record": func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			codexConfig, mine := setUpWithCodexHome(t)
			if err := damage(testApp.agentHomesPath()); err != nil {
				t.Fatal(err)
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
		})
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
