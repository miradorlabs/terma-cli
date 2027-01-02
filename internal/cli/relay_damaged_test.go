package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func TestSetupRepairsADamagedRelayAddress(t *testing.T) {
	for _, damaged := range []string{"{not json", "0.0.0.0:43180", "127.0.0.1"} {
		t.Run(damaged, func(t *testing.T) {
			setupMachine(t, newFakeAuth(t))
			if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
				t.Fatalf("setup: %v\n%s", err, out)
			}
			path := filepath.Join(claim.Dir(testApp.stateDir), daemon.AddrFile)
			put(t, path, damaged+"\n")
			out, err := runTerma(t, "setup", "--harness", "codex")
			if err != nil {
				t.Fatalf("setup with a damaged address: %v\n%s", err, out)
			}
			if !strings.Contains(out, "saved address was damaged") {
				t.Errorf("setup did not say it replaced the address:\n%s", out)
			}
			if data, _ := os.ReadFile(path); strings.TrimSpace(string(data)) != claim.DefaultAddr {
				t.Errorf("setup left the address %q", data)
			}
			if data, _ := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")); !strings.Contains(string(data), "http://"+claim.DefaultAddr) {
				t.Errorf("Codex is not pointed at the relay:\n%s", data)
			}
		})
	}
}

func TestARelayRepairReachesEveryChosenAgent(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	if out, err := runTerma(t, "setup", "--harness", "codex,opencode"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	put(t, claim.TokenPath(testApp.stateDir), "\x00\x00\x00")
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	token, err := daemon.Token(testApp.stateDir)
	if err != nil || !validRelayToken(token) {
		t.Fatalf("setup left the token %q, %v", token, err)
	}
	opencode, _ := testApp.agents.Find[agents.Exporting]("opencode")
	path, err := opencode.Harness().ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), token) {
		t.Errorf("OpenCode still presents the old token (%v)", err)
	}
}

func TestADamagedRelayTokenDoesNotComeBackAfterTeardown(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	put(t, claim.TokenPath(testApp.stateDir), "\x00\x00\x00")
	if out, err := runTerma(t, "teardown", "--yes"); err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if token, err := daemon.Token(testApp.stateDir); err != nil || !validRelayToken(token) {
		t.Fatalf("setup left the token %q, %v", token, err)
	}
}

func TestDoctorFindsAndSetupRepairsAnUnusableRelayToken(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	put(t, filepath.Join(claim.Dir(testApp.stateDir), daemon.AddrFile), freeAddr(t)+"\n")
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	path := claim.TokenPath(testApp.stateDir)
	check := func() doctor.Check {
		return doctor.RelayCheck(testApp.agents, testApp.relayFacts(), testApp.storedKeys, "proj_x", "", []string{"codex"}, "terma setup")
	}
	for name, damage := range map[string]func(){
		"empty":  func() { put(t, path, "") },
		"zeroed": func() { put(t, path, "\x00\x00\x00") },
		"blank":  func() { put(t, path, " \n") },
		"unreadable": func() {
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
		},
	} {
		if c := check(); strings.Contains(c.Detail, "token") {
			t.Fatalf("%s: doctor complains about a good token: %+v", name, c)
		}
		damage()
		if c := check(); c.Status != doctor.Fail || !strings.Contains(c.Detail, "token") || c.Fix != "terma setup" {
			t.Errorf("%s: doctor reports %+v", name, c)
		}
		if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
			t.Fatalf("%s: setup: %v\n%s", name, err, out)
		}
		token, err := daemon.Token(testApp.stateDir)
		if err != nil || token == "" {
			t.Fatalf("%s: setup left the token %q, %v", name, token, err)
		}
		if data, _ := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")); !strings.Contains(string(data), token) {
			t.Errorf("%s: Codex does not present the new token", name)
		}
	}
}

func TestSetupReplacesARelayTokenCutShort(t *testing.T) {
	codexConfig, _ := setUpWithCodexHome(t)
	path := claim.TokenPath(testApp.stateDir)
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	put(t, path, string(whole[:12]))
	if out, err := runTerma(t, "setup", "--harness", "claude"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	token, err := daemon.Token(testApp.stateDir)
	if err != nil || len(token) != len(strings.TrimSpace(string(whole))) {
		t.Fatalf("the token is %q (%v)", token, err)
	}
	if data, _ := os.ReadFile(codexConfig); !strings.Contains(string(data), "Bearer "+token+`"`) {
		t.Errorf("Codex was not given the new token:\n%s", data)
	}
}

func TestSetupNamesTheOtherFoldersAfterTheRelayChanged(t *testing.T) {
	first, _ := setUpWithCodexHome(t)
	data, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), "log_user_prompt = true", "log_user_prompt = false", 1)
	if changed == string(data) {
		t.Fatalf("no prompt setting to change:\n%s", data)
	}
	put(t, first, changed)
	t.Setenv("CODEX_HOME", t.TempDir())
	setup := func(args ...string) string {
		t.Helper()
		out, err := runTerma(t, append([]string{"setup", "--yes"}, args...)...)
		if err != nil {
			t.Fatalf("setup %v: %v\n%s", args, err, out)
		}
		return out
	}
	advice := "CODEX_HOME=" + output.TildePath(filepath.Dir(first)) + " still have the relay's old address or token"
	if out := setup("--harness", "codex,claude"); strings.Contains(out, advice) {
		t.Errorf("nothing changed, but setup says so:\n%s", out)
	}
	put(t, claim.TokenPath(testApp.stateDir), "short")
	if out := setup("--harness", "claude"); !strings.Contains(out, advice) {
		t.Errorf("a new token: setup does not name the first Codex folder:\n%s", out)
	}
	if out := setup("--relay-addr", freeAddr(t)); !strings.Contains(out, advice) {
		t.Errorf("a new address: setup does not name the first Codex folder:\n%s", out)
	}
	if data, _ := os.ReadFile(first); string(data) != changed {
		t.Errorf("setup elsewhere changed the first Codex folder:\n%s", data)
	}
}

func TestAnAgentThatCannotTakeTheNewTokenDoesNotStopTheOthers(t *testing.T) {
	codexConfig, _ := setUpWithCodexHome(t)
	grok := t.TempDir()
	t.Setenv("GROK_HOME", grok)
	if out, err := runTerma(t, "setup", "--harness", "claude,codex,grok"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	put(t, codexConfig, "[otel\n")
	put(t, claim.TokenPath(testApp.stateDir), "short")
	out, err := runTerma(t, "setup", "--harness", "claude")
	if err != nil || !strings.Contains(out, "does not have the relay's new address or token") {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	token, err := daemon.Token(testApp.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	given := false
	_ = filepath.WalkDir(grok, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			data, _ := os.ReadFile(path)
			given = given || strings.Contains(string(data), token)
		}
		return nil
	})
	if !given {
		t.Errorf("Grok was not given the new token:\n%s", out)
	}
}

func TestProjectsSaysASignInForAnotherHostSendsNothing(t *testing.T) {
	setUpWithCodexHome(t)
	if out, err := runTerma(t, "projects"); err != nil || !strings.Contains(out, "All set") {
		t.Fatalf("projects: %v\n%s", err, out)
	}
	out, err := runTerma(t, "projects", "--auth-url", "http://127.0.0.1:1")
	if err != nil || strings.Contains(out, "All set") || !strings.Contains(out, "signed in against a different environment") {
		t.Errorf("projects: %v\n%s", err, out)
	}
}
