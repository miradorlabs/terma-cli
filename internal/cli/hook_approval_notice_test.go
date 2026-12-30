package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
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
	approveCodexHooks(t, hooksPath)
	if earlierRelease {
		approveAnAsyncPromptHook(t, hooksPath, configPath)
	}
	if a, ok := testApp.agents.Find[agents.UserHooksTrust]("codex"); !ok {
		t.Fatal("codex takes no hook approvals")
	} else if _, trusted, err := a.UserHooksTrusted(); err != nil || !trusted {
		t.Fatalf("the hooks are not approved to begin with (%v)", err)
	}
	markReady(t, testApp.stateDir)
	return hooksPath, configPath
}

func approveCodexHooks(t *testing.T, hooksPath string) {
	t.Helper()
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

func replacePromptCommand(t *testing.T, hooksPath, command string) {
	t.Helper()
	data, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	prompt := file.Hooks["UserPromptSubmit"][0]["hooks"].([]any)[0].(map[string]any)
	prompt["command"] = command
	if _, ok := prompt["commandWindows"]; ok {
		prompt["commandWindows"] = command
	}
	if data, err = json.Marshal(file); err != nil {
		t.Fatal(err)
	}
	replaceFile(t, hooksPath, string(data))
}

func approvalNotice(t *testing.T, name string) string {
	t.Helper()
	var out bytes.Buffer
	name, flag, _ := strings.Cut(name, " --")
	cmd := &cobra.Command{Use: name}
	if flag != "" {
		cmd.Flags().Bool(flag, true, "")
	}
	cmd.SetErr(&out)
	cmd.SetContext(t.Context())
	testApp.tellHookApprovals(cmd, true)
	return out.String()
}

func TestAnUpgradeThatChangesAHandApprovedHookSaysToApproveIt(t *testing.T) {
	for name, refresh := range map[string]func(*testing.T){
		"the command refreshes": func(t *testing.T) {
			testApp.refreshAfterUpgrade(t.Context(), io.Discard)
		},
		"the new relay refreshed first": func(t *testing.T) {
			r := testApp.refresher()
			r.Background, r.RelayService, r.Migrate = true, nil, nil
			if _, err := r.AfterUpgrade(t.Context()); err != nil {
				t.Fatal(err)
			}
		},
		"the old relay ran update --refresh": func(t *testing.T) {
			if out, err := runTerma(t, "update", "--refresh"); err != nil || strings.Count(out, approveHooksStep) != 1 {
				t.Fatalf("update --refresh (%v) does not say to approve the hook once:\n%s", err, out)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			hooksPath, configPath := codexHooksApprovedByHand(t, true)
			older, _ := os.ReadFile(hooksPath)
			before, _ := os.ReadFile(configPath)
			refresh(t)
			if newer, err := os.ReadFile(hooksPath); err != nil || bytes.Equal(older, newer) {
				t.Fatalf("the refresh did not change the prompt hook (%v)", err)
			}
			for range 2 {
				if out := approvalNotice(t, "status"); strings.Count(out, approveHooksStep) != 1 {
					t.Fatalf("a command does not say to approve the changed hook once:\n%s", out)
				}
			}
			if after, _ := os.ReadFile(configPath); !bytes.Equal(before, after) {
				t.Error("terma approved a hook the person approves by hand")
			}
			approveCodexHooks(t, hooksPath)
			if out := approvalNotice(t, "status"); out != "" {
				t.Errorf("still said once the hooks are approved:\n%s", out)
			}
		})
	}
}

func TestTheApprovalNoticeComesOnlyWhenAnApprovalIsMissing(t *testing.T) {
	for name, tc := range map[string]struct {
		changed bool
		command string
		arrange func(t *testing.T, hooksPath, configPath string)
		want    int
	}{
		"approved": {command: "status"},
		"changed":  {changed: true, command: "status", want: 1},
		"only another profile uses Codex": {changed: true, command: "status", want: 1, arrange: func(t *testing.T, _, _ string) {
			if err := config.UpdateFile(testApp.dir, func(f *config.File) {
				f.Profiles["work"], f.Profiles["empty"] = &config.Profile{Harnesses: []string{"claude"}}, nil
				f.ActiveProfile = "work"
			}); err != nil {
				t.Fatal(err)
			}
		}},
		"no profile uses Codex": {changed: true, command: "status", arrange: func(t *testing.T, _, _ string) {
			if err := config.UpdateProfile(testApp.dir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = []string{"claude"} }); err != nil {
				t.Fatal(err)
			}
		}},
		"the changed hook is switched off": {changed: true, command: "status", arrange: func(t *testing.T, _, configPath string) {
			data, _ := os.ReadFile(configPath)
			off := regexp.MustCompile(`(user_prompt_submit[^\n]*\]\n)`).ReplaceAll(data, []byte("${1}enabled = false\n"))
			if bytes.Equal(data, off) {
				t.Fatal("nothing was switched off")
			}
			replaceFile(t, configPath, string(off))
		}},
		"no hooks file": {changed: true, command: "status", arrange: func(t *testing.T, hooksPath, _ string) {
			if err := os.Remove(hooksPath); err != nil {
				t.Fatal(err)
			}
		}},
		"an unreadable hooks file": {changed: true, command: "status", arrange: func(t *testing.T, hooksPath, _ string) {
			replaceFile(t, hooksPath, "{ not json")
		}},
		"an unreadable trust record": {changed: true, command: "status", arrange: func(t *testing.T, _, configPath string) {
			replaceFile(t, configPath, "[ not toml")
		}},
		"terma was removed": {changed: true, command: "status", arrange: func(t *testing.T, _, _ string) {
			if err := os.Remove(filepath.Join(testApp.stateDir, config.StateFormatFile)); err != nil {
				t.Fatal(err)
			}
		}},
		"JSON output": {changed: true, command: "projects --json"},
		"doctor, whose report came before the refresh":        {changed: true, command: "doctor", want: 1},
		"setup, which may have asked about other agents only": {changed: true, command: "setup", want: 1},
		"another program behind Terma's own check": {changed: true, command: "status", arrange: func(t *testing.T, hooksPath, _ string) {
			replacePromptCommand(t, hooksPath, hookmgr.UserHookCommand("/opt/other")("codex-user-prompt-submit"))
		}},
		"another command in the changed hook's place": {changed: true, command: "status", arrange: func(t *testing.T, hooksPath, _ string) {
			replacePromptCommand(t, hooksPath, "other hook")
		}},
		"teardown":        {changed: true, command: "teardown"},
		"an agent's hook": {changed: true, command: "hook"},
	} {
		t.Run(name, func(t *testing.T) {
			hooksPath, configPath := codexHooksApprovedByHand(t, tc.changed)
			testApp.refreshAfterUpgrade(t.Context(), io.Discard)
			if tc.arrange != nil {
				tc.arrange(t, hooksPath, configPath)
			}
			if out := approvalNotice(t, tc.command); strings.Count(out, approveHooksStep) != tc.want || tc.want == 0 && out != "" {
				t.Errorf("want the step %d times, got:\n%s", tc.want, out)
			}
		})
	}
}
