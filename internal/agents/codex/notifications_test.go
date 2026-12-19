package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func promptEnv(t *testing.T, notify bool) (hookrun.Env, string, *bytes.Buffer) {
	t.Helper()
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	out := &bytes.Buffer{}
	return hookrun.Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Getenv: hookruntest.Getenv(notify), Now: now, Stdout: out}, root, out
}

func submit(t *testing.T, env hookrun.Env, root string) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"session_id": "sess-1", "cwd": root, "hook_event_name": "UserPromptSubmit", "prompt": "hi"})
	env.Stdin = bytes.NewReader(payload)
	if err := userPromptSubmit(context.Background(), env); err != nil {
		t.Fatal(err)
	}
}

func TestCodexPromptShowsNotificationsOnce(t *testing.T) {
	env, root, out := promptEnv(t, true)
	hookruntest.SeedInbox(t, env.StateDir, codexSourceSystem, "sess-1", env.Account, env.Now)
	submit(t, env, root)
	var got promptOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	c := got.HookSpecificOutput.AdditionalContext
	if got.HookSpecificOutput.HookEventName != "UserPromptSubmit" || !strings.Contains(c, "### **:: Terma**") || strings.Contains(c, "AskUserQuestion") != false || !strings.Contains(c, "by ending your reply with a numbered list") ||
		!strings.Contains(c, "<terma_data>\nTerma items:\n- [SCORE] Session score 71 (was 55): State the goal first\n- [ASK add_rule] Run the tests: run go test before finishing | Proposed change: Add a rule to run go test before finishing") {
		t.Errorf("model context = %+v", got.HookSpecificOutput)
	}
	if strings.Contains(out.String(), "systemMessage") {
		t.Errorf("printed a system message: %s", out.String())
	}
	out.Reset()
	submit(t, env, root)
	if out.Len() != 0 {
		t.Errorf("printed again: %q", out.String())
	}
}

func TestCodexPromptPrintsNothingWithoutAnInboxForThisAccount(t *testing.T) {
	for _, c := range []struct {
		name   string
		notify bool
		seed   string
	}{
		{"no inbox", true, ""},
		{"another account's inbox", true, "2222222222222222"},
		{"muted by TERMA_NOTIFICATIONS", false, hookruntest.NotifyAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			env, root, out := promptEnv(t, c.notify)
			if c.seed != "" {
				hookruntest.SeedInbox(t, env.StateDir, codexSourceSystem, "sess-1", c.seed, env.Now)
			}
			submit(t, env, root)
			submit(t, env, root)
			if out.Len() != 0 {
				t.Errorf("printed %q", out.String())
			}
		})
	}
}

func TestCodexAsyncPromptHookMigratesToSync(t *testing.T) {
	a, hooksFile, configPath := approvalSandbox(t)
	i := slices.IndexFunc(codexHooks, func(h struct {
		Event   string
		Hook    string
		Async   bool
		Timeout int
		Matcher string
	}) bool {
		return h.Event == "UserPromptSubmit"
	})
	codexHooks[i].Async = true
	t.Cleanup(func() { codexHooks[i].Async = false })
	apply := func() {
		plan, err := planUserHooks(filepath.Dir(hooksFile), testCommand, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(filepath.Dir(hooksFile), plan); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	if _, err := a.SyncHookTrust(hooksFile, testCommand, agents.TrustInstall); err != nil {
		t.Fatal(err)
	}
	codexHooks[i].Async = false
	before := read(t, configPath)
	apply()
	doc := parseCodex(t, read(t, hooksFile))
	if prompt := doc.Hooks["UserPromptSubmit"]; len(prompt) != 1 || prompt[0].Hooks[0].Async {
		t.Fatalf("the prompt hook is not one synchronous entry after the upgrade: %+v", prompt)
	}
	done, err := a.SyncHookTrust(hooksFile, testCommand, agents.TrustRefresh)
	if err != nil || done.Approved != 1 {
		t.Fatalf("refresh approved %+v, %v; want only the changed prompt hook", done, err)
	}
	entries, err := ownEntries(hooksFile, testCommand)
	if err != nil {
		t.Fatal(err)
	}
	after := read(t, configPath)
	for _, e := range entries {
		if e.Event == "UserPromptSubmit" && !strings.Contains(after, e.Hash) {
			t.Fatalf("the synchronous prompt hook's hash %s is not trusted:\n%s", e.Hash, after)
		}
	}
	if after == before {
		t.Fatal("refresh left the async hook's hash")
	}
}
