package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func userHooked(t *testing.T) (codexHome, hooksFile string) {
	t.Helper()
	return userHookedWith(t, testCommand)
}

func userHookedWith(t *testing.T, command func(string) string) (codexHome, hooksFile string) {
	t.Helper()
	codexHome, _ = filepath.EvalSymlinks(t.TempDir())
	t.Setenv("CODEX_HOME", codexHome)
	plan, err := planUserHooks(codexHome, command, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(codexHome, plan); err != nil {
		t.Fatal(err)
	}
	return codexHome, filepath.Join(codexHome, "hooks.json")
}

func TestUserHooksTrustedFollowsTheRecordedHashes(t *testing.T) {
	codexHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexHome)
	if present, _, err := (Agent{}).UserHooksTrusted(); err != nil || present {
		t.Fatalf("no hooks file: present %v, %v", present, err)
	}
	write := func(terma string) {
		t.Helper()
		plan, err := planUserHooks(codexHome, hookmgr.UserHookCommand(terma), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookmgr.Apply(codexHome, plan); err != nil {
			t.Fatal(err)
		}
	}
	write("/opt/terma/bin/terma")
	if present, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || !present || trusted {
		t.Fatalf("fresh hooks: present %v trusted %v, %v", present, trusted, err)
	}
	hooksFile := filepath.Join(codexHome, "hooks.json")
	entries, err := termaEntriesIn(hooksFile)
	if err != nil || len(entries) == 0 {
		t.Fatalf("terma's entries: %v (%d)", err, len(entries))
	}
	var config strings.Builder
	for _, e := range entries {
		config.WriteString("[hooks.state." + quoteTOMLString(hooksFile+":"+e.Key()) + "]\ntrusted_hash = \"" + e.Hash + "\"\n\n")
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(config.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || !trusted {
		t.Fatalf("every entry trusted: %v, %v", trusted, err)
	}
	trustedConfig := config.String()
	for _, c := range []struct {
		key  string
		want bool
	}{{"pre_tool_use:9:0", true}, {"post_tool_use:0:0", false}} {
		header := "[hooks.state." + quoteTOMLString(hooksFile+":"+c.key) + "]\n"
		disabled := trustedConfig + header + "enabled = false\n"
		if strings.Contains(trustedConfig, header) {
			disabled = strings.Replace(trustedConfig, header, header+"enabled = false\n", 1)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(disabled), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || trusted != c.want {
			t.Fatalf("%s switched off: trusted %v, want %v (%v)", c.key, trusted, c.want, err)
		}
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(trustedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	write("/usr/local/bin/terma")
	if _, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || trusted {
		t.Fatalf("rewritten hooks still trusted: %v, %v", trusted, err)
	}
}

func TestUserHooksTrustedNeedsEveryEntry(t *testing.T) {
	codexHome, hooksFile := userHooked(t)
	entries, err := termaEntriesIn(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	var config strings.Builder
	for _, e := range entries {
		config.WriteString("[hooks.state." + quoteTOMLString(hooksFile+":"+e.Key()) + "]\ntrusted_hash = \"" + e.Hash + "\"\n\n")
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(config.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc["hooks"], "PostToolUse")
	if raw, err = json.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if present, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || !present || trusted {
		t.Fatalf("no PostToolUse entry: present %v trusted %v, %v", present, trusted, err)
	}
}

func TestApprovalsAreReadUnderTheKeyCodexUses(t *testing.T) {
	runningOnWindows(t, runtime.GOOS == "windows")
	terma := "/opt/terma/bin/terma"
	if runtime.GOOS == "windows" {
		terma = `C:\terma\terma.exe`
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, link, dotfiles := filepath.Join(root, "real"), filepath.Join(root, ".codex"), filepath.Join(root, "dotfiles.json")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	plan, err := planUserHooks(home, hookmgr.UserHookCommand(terma), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(hookmgr.Apply(home, plan), os.Rename(filepath.Join(home, "hooks.json"), dotfiles)); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Symlink(home, link), os.Symlink(dotfiles, filepath.Join(home, "hooks.json"))); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	entries, err := termaEntriesIn(dotfiles)
	if err != nil || len(entries) == 0 {
		t.Fatalf("terma's entries: %v (%d)", err, len(entries))
	}
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	repo, linkedRepo := filepath.Join(root, "repo"), filepath.Join(root, "links", "repo")
	if err := errors.Join(os.Mkdir(repo, 0o700), os.Mkdir(filepath.Dir(linkedRepo), 0o700), os.Symlink(repo, linkedRepo)); err != nil {
		t.Fatal(err)
	}
	linked, resolved := filepath.Join(link, "hooks.json"), filepath.Join(home, "hooks.json")
	homes := []struct{ dir, codexHome, key string }{
		{root, "", linked}, {root, link, resolved}, {root, ".codex", resolved}, {root, home, resolved}, {linkedRepo, "../.codex", resolved},
	}
	otherCase := filepath.Join(root, "REAL")
	if _, err := os.Stat(otherCase); err == nil {
		homes = append(homes, struct{ dir, codexHome, key string }{root, otherCase, resolved})
	}
	for _, tc := range homes {
		if runtime.GOOS == "windows" && tc.dir == linkedRepo {
			continue
		}
		t.Chdir(tc.dir)
		t.Setenv("CODEX_HOME", tc.codexHome)
		for _, approved := range []string{linked, resolved, dotfiles} {
			var record strings.Builder
			for _, path := range []string{linked, resolved, dotfiles} {
				for _, e := range entries {
					hash := e.Hash
					if path != approved {
						hash = "sha256:older"
					}
					fmt.Fprintf(&record, "[hooks.state.%s]\ntrusted_hash = %q\n\n", quoteTOMLString(path+":"+e.Key()), hash)
				}
			}
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(record.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			want := approved == tc.key
			if _, trusted, err := (Agent{}).UserHooksTrusted(); err != nil || trusted != want {
				t.Errorf("CODEX_HOME=%q approved under %s: trusted %v (%v), want %v", tc.codexHome, approved, trusted, err, want)
			}
			if waiting, err := (Agent{}).UserHooksAwaitApproval(terma); err != nil || waiting == want {
				t.Errorf("CODEX_HOME=%q approved under %s: awaits approval %v (%v), want %v", tc.codexHome, approved, waiting, err, !want)
			}
		}
	}
}

func TestOnlyAHookTermaWroteAwaitsApproval(t *testing.T) {
	terma := hookmgr.UserHookCommand(`C:\terma\terma.exe`)
	launchedBy := func(cmd string) string {
		line, _ := hookmgr.WindowsHookCommand(cmd, terma("codex-user-prompt-submit"))
		return line
	}
	for name, tc := range map[string]struct {
		unapproved, windows string
	}{
		"Terma's own hook, not approved": {unapproved: "Stop"},
		"another command":                {windows: "other.exe"},
		"another launcher":               {windows: launchedBy(`C:\other\cmd.exe`)},
	} {
		t.Run(name, func(t *testing.T) {
			runningOnWindows(t, true)
			codexHome, hooksFile := userHookedWith(t, terma)
			entries, err := termaEntriesIn(hooksFile)
			if err != nil || len(entries) != len(codexHooks) {
				t.Fatalf("%d of %d entries (%v)", len(entries), len(codexHooks), err)
			}
			var record strings.Builder
			for _, e := range entries {
				if e.Event == tc.unapproved {
					continue
				}
				fmt.Fprintf(&record, "[hooks.state.%s]\ntrusted_hash = %q\n\n", quoteTOMLString(hooksFile+":"+e.Key()), e.Hash)
			}
			var doc map[string]map[string][]struct {
				Matcher string           `json:"matcher,omitempty"`
				Hooks   []map[string]any `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(read(t, hooksFile)), &doc); err != nil {
				t.Fatal(err)
			}
			if hook := doc["hooks"]["UserPromptSubmit"][0].Hooks[0]; tc.windows != "" {
				hook["commandWindows"] = tc.windows
			}
			edited, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(os.WriteFile(hooksFile, edited, 0o600), os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(record.String()), 0o600)); err != nil {
				t.Fatal(err)
			}
			if waiting, err := (Agent{}).UserHooksAwaitApproval(`C:\terma\terma.exe`); err != nil || waiting != (tc.unapproved != "") {
				t.Errorf("awaits approval %v (%v), want %v", waiting, err, tc.unapproved != "")
			}
		})
	}
}

func TestHooksUnderAnotherPathToTheSameBinaryAwaitApproval(t *testing.T) {
	dir := t.TempDir()
	installed, link, other := filepath.Join(dir, "terma.exe"), filepath.Join(dir, "link.exe"), filepath.Join(t.TempDir(), "terma.exe")
	if err := errors.Join(os.WriteFile(installed, []byte("terma"), 0o755), os.Link(installed, link), os.WriteFile(other, []byte("other"), 0o755)); err != nil {
		t.Fatal(err)
	}
	for recorded, want := range map[string]bool{installed: true, link: true, "terma": true, other: false} {
		userHookedWith(t, hookmgr.UserHookCommand(recorded))
		if waiting, err := (Agent{}).UserHooksAwaitApproval(installed); err != nil || waiting != want {
			t.Errorf("hooks that run %s: awaits approval %v (%v), want %v", recorded, waiting, err, want)
		}
	}
}
