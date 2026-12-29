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
)

const approveHooksStep = "Approve Terma's hooks in Codex"

func codexHooksApprovedByHand(t *testing.T, earlierRelease bool) (hooksPath, configPath string) {
	t.Helper()
	useConfigDir(t, t.TempDir())
	sandboxMachine(t)
	original := testApp.version
	testApp.version = "9.9.9"
	t.Cleanup(func() { testApp.version = original })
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
	if steps := testApp.globalMode().TrustSteps([]string{"codex"}); len(steps) != 0 {
		t.Fatalf("the hooks are not approved to begin with: %q", steps)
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
	for name, first := range map[string]func(*testing.T){
		"the command refreshes":                     func(*testing.T) {},
		"the new relay refreshed first":             relayStarts,
		"the old relay ran update --refresh before": oldRelayRefreshes,
	} {
		t.Run(name, func(t *testing.T) {
			_, configPath := codexHooksApprovedByHand(t, true)
			before, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			first(t)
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

func TestAFailingRefreshDoesNotRepeatTheApprovalStep(t *testing.T) {
	codexHooksApprovedByHand(t, true)
	claude := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	settings := filepath.Join(claude, "settings.json")
	replaceFile(t, settings, "{ not json")
	said := 0
	for range 3 {
		var out bytes.Buffer
		testApp.refreshAfterUpgrade(context.Background(), &out)
		if !strings.Contains(out.String(), "could not refresh") {
			t.Fatalf("the refresh did not fail:\n%s", &out)
		}
		said += strings.Count(out.String(), approveHooksStep)
	}
	replaceFile(t, settings, "{}")
	for range 2 {
		var out bytes.Buffer
		testApp.refreshAfterUpgrade(context.Background(), &out)
		said += strings.Count(out.String(), approveHooksStep)
	}
	if said != 1 {
		t.Errorf("said %d times, want once, when the refresh is done", said)
	}
}
