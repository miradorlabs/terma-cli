package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func codexHomeWith(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCodexHookTrustUnreviewed(t *testing.T) {
	codexHomeWith(t, "model = \"gpt-6\"\n")
	trust, err := (exporter{}).hookTrustFor("/repo/.codex/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	if trust.Reviewed() || trust.Entries != 0 || trust.Trusted != 0 {
		t.Fatalf("want no record at all, got %+v", trust)
	}
}

func TestCodexHookTrustCountsOnlyThisFile(t *testing.T) {
	codexHomeWith(t, `
[hooks.state."/repo/.codex/hooks.json:session_start:0:0"]
trusted_hash = "sha256:aaa"
enabled = true

[hooks.state."/repo/.codex/hooks.json:post_tool_use:0:0"]
trusted_hash = "sha256:bbb"

[hooks.state."/repo/.codex/hooks.json:session_end:0:0"]
enabled = false
trusted_hash = "sha256:ccc"

[hooks.state."/Users/dev/.codex/hooks.json:stop:0:0"]
trusted_hash = "sha256:ddd"
`)
	trust, err := (exporter{}).hookTrustFor("/repo/.codex/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	if !trust.Reviewed() {
		t.Fatal("want the file reported as reviewed")
	}
	if trust.Entries != 3 {
		t.Fatalf("Entries = %d, want 3", trust.Entries)
	}
	if trust.Trusted != 3 {
		t.Fatalf("Trusted = %d, want 3", trust.Trusted)
	}
	if len(trust.DisabledKeys) != 1 || !trust.DisabledKeys["session_end:0:0"] {
		t.Fatalf("DisabledKeys = %v, want session_end:0:0", trust.DisabledKeys)
	}
}

func TestCodexHookTrustSeenButNotTrusted(t *testing.T) {
	codexHomeWith(t, `
[hooks.state."/repo/.codex/hooks.json:session_start:0:0"]
enabled = true
`)
	trust, err := (exporter{}).hookTrustFor("/repo/.codex/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	if !trust.Reviewed() {
		t.Fatal("an entry exists, so the file has been seen")
	}
	if trust.Trusted != 0 {
		t.Fatalf("Trusted = %d, want 0 without a hash", trust.Trusted)
	}
}

func TestCodexHookTrustWithoutAConfig(t *testing.T) {
	codexHomeWith(t, "")
	trust, err := (exporter{}).hookTrustFor("/repo/.codex/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	if trust.Reviewed() {
		t.Fatalf("want no record, got %+v", trust)
	}
}

func TestCodexHookTrustPrefersThePathCodexUses(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, link := filepath.Join(root, "real"), filepath.Join(root, ".codex")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	record := func(dir, hash string) string {
		return fmt.Sprintf("[hooks.state.%q]\ntrusted_hash = %q\n", filepath.Join(dir, "hooks.json")+":stop:0:0", hash)
	}
	for path, content := range map[string]string{"hooks.json": "{}", "config.toml": record(home, "resolved") + record(link, "link")} {
		if err := os.WriteFile(filepath.Join(home, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Chdir(root)
	for _, tc := range []struct{ codexHome, want string }{{"", "link"}, {link, "resolved"}, {".codex", "resolved"}} {
		t.Setenv("CODEX_HOME", tc.codexHome)
		hooksPath, err := userHooksPath()
		if err != nil {
			t.Fatal(err)
		}
		for range 20 {
			trust, err := (exporter{}).hookTrustFor(hooksPath)
			if err != nil || trust.Entries != 1 || trust.TrustedHashes["stop:0:0"] != tc.want {
				t.Fatalf("CODEX_HOME=%q: %+v, %v, want the %s record", tc.codexHome, trust, err, tc.want)
			}
		}
	}
}
