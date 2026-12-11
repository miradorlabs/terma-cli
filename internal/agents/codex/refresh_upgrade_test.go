package codex

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/refresh"
)

func TestUpdateRefreshMakesAReleasedAsyncPromptHookSync(t *testing.T) {
	codexHome, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("CODEX_HOME", codexHome)
	hooksFile, configPath := filepath.Join(codexHome, "hooks.json"), filepath.Join(codexHome, "config.toml")
	released, err := os.ReadFile(filepath.Join("testdata", "release-hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksFile, released, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(userConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	a := Agent{ConfigDir: t.TempDir()}
	command := hookmgr.UserHookCommand("/usr/local/bin/terma")
	restore := asReleased(t)
	if _, err := a.SyncHookTrust(hooksFile, command, agents.TrustInstall); err != nil {
		t.Fatal(err)
	}
	promptHash := func() string {
		entries, err := ownEntries(hooksFile, command)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Event == "UserPromptSubmit" {
				return e.Hash
			}
		}
		t.Fatal("no prompt hook entry")
		return ""
	}
	asyncHash := promptHash()
	restore()
	if prompt := parseCodex(t, read(t, hooksFile)).Hooks["UserPromptSubmit"]; len(prompt) != 1 || !prompt[0].Hooks[0].Async {
		t.Fatalf("the released prompt hook is not async: %+v", prompt)
	}

	r := refresh.Refresher{StateDir: t.TempDir(), Version: "v1.1.0", Getenv: func(string) string { return "" }, Agents: agents.New(a).Support(a)}
	res, err := r.Run(t.Context())
	if err != nil || !slices.Contains(res.Changed, hooksFile) {
		t.Fatalf("terma update --refresh = %+v, %v; want the Codex hooks file changed", res, err)
	}

	if prompt := parseCodex(t, read(t, hooksFile)).Hooks["UserPromptSubmit"]; len(prompt) != 1 || prompt[0].Hooks[0].Async {
		t.Fatalf("the prompt hook is not one synchronous entry after refresh: %+v", prompt)
	}
	syncHash, config := promptHash(), read(t, configPath)
	if syncHash == asyncHash || !strings.Contains(config, syncHash) {
		t.Fatalf("the synchronous prompt hook's hash %s is not trusted:\n%s", syncHash, config)
	}
	if strings.Contains(config, asyncHash) {
		t.Errorf("the async prompt hook's hash %s is still trusted:\n%s", asyncHash, config)
	}
}

func asReleased(t *testing.T) func() {
	t.Helper()
	for i := range codexHooks {
		if codexHooks[i].Event == "UserPromptSubmit" {
			codexHooks[i].Async = true
			restore := func() { codexHooks[i].Async = false }
			t.Cleanup(restore)
			return restore
		}
	}
	t.Fatal("no prompt hook")
	return nil
}
