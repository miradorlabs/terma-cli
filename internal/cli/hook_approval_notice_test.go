package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

const approveHooksStep = "Approve Terma's hooks in Codex"

func codexHooksApprovedByHand(t *testing.T, earlierRelease bool) (hooksPath, configPath string) {
	t.Helper()
	useConfigDir(t, t.TempDir())
	sandboxMachine(t)
	version, managedRoot := testApp.version, testApp.managedRoot
	testApp.version, testApp.managedRoot = "9.9.9", t.TempDir()
	t.Cleanup(func() { testApp.version, testApp.managedRoot = version, managedRoot })
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	hooksPath, configPath = filepath.Join(home, "hooks.json"), filepath.Join(home, "config.toml")
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = []string{"codex"} }); err != nil {
		t.Fatal(err)
	}
	if _, err := testApp.globalMode().ApplyUserHooks([]string{"codex"}, true); err != nil {
		t.Fatal(err)
	}
	terma, err := testApp.hookExecutable()
	if err != nil {
		t.Fatal(err)
	}
	a, ok := testApp.agents.Find[agents.HookTrusting]("codex")
	if !ok {
		t.Fatal("codex takes no hook approvals")
	}
	if _, err := a.SyncHookTrust(hooksPath, hookmgr.UserHookCommand(terma), agents.TrustInstall); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(testApp.dir, config.SetupDir, "codex-hook-trust.json")); err != nil {
		t.Fatal(err)
	}
	if earlierRelease {
		approveAnAsyncPromptHook(t, hooksPath, configPath)
	}
	if steps, err := testApp.globalMode().TrustSteps([]string{"codex"}); err != nil || len(steps) != 0 {
		t.Fatalf("the hooks are not approved to begin with: %q, %v", steps, err)
	}
	markReady(t, testApp.stateDir)
	return hooksPath, configPath
}

func approveAnAsyncPromptHook(t *testing.T, hooksPath, configPath string) {
	t.Helper()
	hooks, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	older := regexp.MustCompile(`("command": "[^\n]*codex-user-prompt-submit[^\n]*",)`).ReplaceAll(hooks, []byte("$1\n\"async\": true,"))
	replaceFile(t, hooksPath, string(older))
	var file struct {
		Hooks map[string][]struct{ Hooks []map[string]any }
	}
	if err := json.Unmarshal(older, &file); err != nil {
		t.Fatal(err)
	}
	prompt := file.Hooks["UserPromptSubmit"][0].Hooks[0]
	if prompt["async"] != true {
		t.Fatalf("the prompt hook is not asynchronous: %v", prompt)
	}
	if w, ok := prompt["commandWindows"]; ok && runtime.GOOS == "windows" {
		prompt["command"] = w
	}
	delete(prompt, "commandWindows")
	var identity bytes.Buffer
	enc := json.NewEncoder(&identity)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"event_name": "user_prompt_submit", "hooks": []any{prompt}}); err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("sha256:%x", sha256.Sum256(bytes.TrimSpace(identity.Bytes())))
	approvals, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	replaceFile(t, configPath, string(regexp.MustCompile(`(user_prompt_submit[^\n]*\]\ntrusted_hash = )"[^"]*"`).ReplaceAll(approvals, []byte(`$1"`+hash+`"`))))
}

func replaceFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAnUpgradeThatChangesAHandApprovedHookSaysToApproveIt(t *testing.T) {
	relayStarts := func(t *testing.T) {
		r := testApp.refresher()
		r.Background, r.RelayService, r.Migrate = true, nil, nil
		if _, err := r.AfterUpgrade(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	oldRelayRefreshes := func(t *testing.T) {
		if out, err := runTerma(t, "update", "--refresh"); err != nil {
			t.Fatalf("update --refresh: %v\n%s", err, out)
		}
	}
	for name, refreshes := range map[string]func(*testing.T){
		"the command refreshes":                     nil,
		"the new relay refreshed first":             relayStarts,
		"the old relay ran update --refresh before": oldRelayRefreshes,
	} {
		t.Run(name, func(t *testing.T) {
			hooksPath, configPath := codexHooksApprovedByHand(t, true)
			before, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if refreshes != nil {
				older, _ := os.ReadFile(hooksPath)
				refreshes(t)
				if newer, err := os.ReadFile(hooksPath); err != nil || bytes.Equal(older, newer) {
					t.Fatalf("the relay did not change the prompt hook (%v):\n%s", err, newer)
				}
			}
			var out bytes.Buffer
			testApp.refreshAfterUpgrade(context.Background(), &out)
			if strings.Count(out.String(), approveHooksStep) != 1 {
				t.Fatalf("the upgrade does not say to approve the changed hook:\n%s", &out)
			}
			if after, _ := os.ReadFile(configPath); !bytes.Equal(before, after) {
				t.Error("the upgrade approved a hook the person approves by hand")
			}
			out.Reset()
			testApp.refreshAfterUpgrade(context.Background(), &out)
			if out.Len() != 0 {
				t.Errorf("said again under the same release:\n%s", &out)
			}
			if again, err := runTerma(t, "update", "--refresh"); err != nil || !strings.Contains(again, approveHooksStep) {
				t.Errorf("update --refresh does not say it while it is still needed (%v):\n%s", err, again)
			}
		})
	}
}

func TestAnUpgradeAsksForNoApprovalThatIsNotMissing(t *testing.T) {
	hooksPath, _ := codexHooksApprovedByHand(t, false)
	var out bytes.Buffer
	testApp.refreshAfterUpgrade(context.Background(), &out)
	if strings.Contains(out.String(), approveHooksStep) {
		t.Errorf("asks to approve hooks that are approved:\n%s", &out)
	}
	if err := os.Remove(hooksPath); err != nil {
		t.Fatal(err)
	}
	if again, err := runTerma(t, "update", "--refresh"); err != nil || strings.Contains(again, approveHooksStep) {
		t.Errorf("asks to approve hooks that are not installed (%v):\n%s", err, again)
	}
}

func TestAnUpgradeUnderAnotherProfileStillSaysToApproveTheChangedHook(t *testing.T) {
	codexHooksApprovedByHand(t, true)
	if err := config.UpdateFile(testApp.dir, func(f *config.File) {
		f.Profiles["work"] = &config.Profile{Harnesses: []string{"claude"}}
		f.Profiles["empty"] = nil
		f.ActiveProfile = "work"
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	testApp.refreshAfterUpgrade(context.Background(), &out)
	if strings.Count(out.String(), approveHooksStep) != 1 {
		t.Errorf("a changed hook only another profile uses is not named:\n%s", &out)
	}
}

func TestAnUpgradeAsksForNoApprovalOfHooksItCannotRead(t *testing.T) {
	hooksPath, _ := codexHooksApprovedByHand(t, false)
	replaceFile(t, hooksPath, "{ not json")
	var out bytes.Buffer
	testApp.refreshAfterUpgrade(context.Background(), &out)
	if strings.Contains(out.String(), approveHooksStep) {
		t.Errorf("asks to approve hooks in a file it cannot read:\n%s", &out)
	}
	if c, ok := doctor.UserHooksCheck(testApp.agents, nil); !ok || !strings.Contains(c.Detail, "could not read") || !strings.Contains(c.Detail, hooksPath) {
		t.Errorf("doctor does not name the file either: %+v", c)
	}
}

func TestARelativeCodexHomeFindsItsApprovals(t *testing.T) {
	hooksPath, _ := codexHooksApprovedByHand(t, false)
	t.Chdir(filepath.Dir(filepath.Dir(hooksPath)))
	t.Setenv("CODEX_HOME", filepath.Base(filepath.Dir(hooksPath)))
	if steps, err := testApp.globalMode().TrustSteps([]string{"codex"}); err != nil || len(steps) != 0 {
		t.Errorf("approved hooks read as unapproved through a relative CODEX_HOME: %q, %v", steps, err)
	}
}

func approvalStepsSaid(t *testing.T) (said int, output string) {
	t.Helper()
	var out bytes.Buffer
	testApp.refreshAfterUpgrade(context.Background(), &out)
	return strings.Count(out.String(), approveHooksStep), out.String()
}

func TestAFailingRefreshDoesNotRepeatTheApprovalStep(t *testing.T) {
	codexHooksApprovedByHand(t, true)
	claude := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	settings := filepath.Join(claude, "settings.json")
	replaceFile(t, settings, "{ not json")
	for range 3 {
		if said, out := approvalStepsSaid(t); said != 0 || !strings.Contains(out, "could not refresh") {
			t.Fatalf("while the refresh fails, the step was said %d times:\n%s", said, out)
		}
	}
	replaceFile(t, settings, "{}")
	for i, want := range []int{1, 0} {
		if said, out := approvalStepsSaid(t); said != want {
			t.Errorf("command %d after the repair said the step %d times, want %d:\n%s", i+1, said, want, out)
		}
	}
}

func TestTheApprovalStepWaitsUntilItCanBeChecked(t *testing.T) {
	for name, block := range map[string]func(t *testing.T, configPath string) (unblock func()){
		"the trust record cannot be read": func(t *testing.T, configPath string) func() {
			whole, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			replaceFile(t, configPath, "[ not toml")
			return func() { replaceFile(t, configPath, string(whole)) }
		},
		"Codex's home is another folder without the hooks": func(t *testing.T, configPath string) func() {
			t.Setenv("CODEX_HOME", t.TempDir())
			return func() { t.Setenv("CODEX_HOME", filepath.Dir(configPath)) }
		},
		"the config is in another folder": func(t *testing.T, _ string) func() {
			dir := testApp.dir
			testApp.dir = t.TempDir()
			return func() { testApp.dir = dir }
		},
		"another config folder is checked first, without Codex": func(t *testing.T, _ string) func() {
			dir := testApp.dir
			testApp.dir = t.TempDir()
			if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = []string{"claude"} }); err != nil {
				t.Fatal(err)
			}
			return func() { testApp.dir = dir }
		},
		"another command holds the refresh": func(t *testing.T, _ string) func() {
			unlock, err := selfupdate.LockRefresh(t.Context(), testApp.stateDir, false)
			if err != nil {
				t.Fatal(err)
			}
			return unlock
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, configPath := codexHooksApprovedByHand(t, true)
			if out, err := runTerma(t, "update", "--refresh"); err != nil {
				t.Fatalf("update --refresh: %v\n%s", err, out)
			}
			unblock := block(t, configPath)
			if said, out := approvalStepsSaid(t); said != 0 {
				t.Errorf("said %d times before it could be checked:\n%s", said, out)
			}
			unblock()
			for i, want := range []int{1, 0} {
				if said, out := approvalStepsSaid(t); said != want {
					t.Errorf("command %d afterwards said the step %d times, want %d:\n%s", i+1, said, want, out)
				}
			}
		})
	}
}

func TestTheApprovalStepLeavesRemovedStateAlone(t *testing.T) {
	codexHooksApprovedByHand(t, true)
	if out, err := runTerma(t, "update", "--refresh"); err != nil {
		t.Fatalf("update --refresh: %v\n%s", err, out)
	}
	marker := filepath.Join(testApp.stateDir, selfupdate.Dir, "refreshed.json")
	before, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(testApp.stateDir, selfupdate.Dir, "refresh.lock")
	for _, path := range []string{filepath.Join(testApp.stateDir, config.StateFormatFile), lock} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	selfupdate.SayApprovals(t.Context(), testApp.stateDir, testApp.dir, testApp.version, func() error {
		t.Error("checks approvals after terma was removed")
		return nil
	})
	if after, err := os.ReadFile(marker); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the marker changed after terma was removed: %s, %v", after, err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Errorf("the refresh lock came back after terma was removed: %v", err)
	}
}

func TestTheSameRelativeConfigFolderElsewhereIsAnotherConfig(t *testing.T) {
	codexHooksApprovedByHand(t, true)
	if out, err := runTerma(t, "update", "--refresh"); err != nil {
		t.Fatalf("update --refresh: %v\n%s", err, out)
	}
	for i := range 2 {
		t.Chdir(t.TempDir())
		said := false
		selfupdate.SayApprovals(t.Context(), testApp.stateDir, ".terma", testApp.version, func() error {
			said = true
			return nil
		})
		if !said {
			t.Errorf("folder %d was taken for one already checked", i+1)
		}
	}
}

type closedOutput struct{}

func (closedOutput) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestAnApprovalStepThatCouldNotBeWrittenIsSaidLater(t *testing.T) {
	codexHooksApprovedByHand(t, true)
	testApp.refreshAfterUpgrade(context.Background(), closedOutput{})
	if said, out := approvalStepsSaid(t); said != 1 {
		t.Errorf("said %d times, want once:\n%s", said, out)
	}
}

func TestWithoutCodexTheApprovalCheckRunsOnce(t *testing.T) {
	codexHooksApprovedByHand(t, true)
	if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = []string{"claude"} }); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	if said, out := approvalStepsSaid(t); said != 0 {
		t.Fatalf("said %d times without Codex:\n%s", said, out)
	}
	selfupdate.SayApprovals(t.Context(), testApp.stateDir, testApp.dir, testApp.version, func() error {
		t.Error("the check runs again")
		return nil
	})
}
