//go:build unix

package pi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

func TestConfigureRelayLeavesAnEquivalentExtensionAlone(t *testing.T) {
	dir, terma := relayIn(t)
	link := filepath.Join(t.TempDir(), "terma")
	if err := os.Symlink(terma, link); err != nil {
		t.Fatal(err)
	}
	setUp(t, link, "hook")
	path := filepath.Join(dir, "extensions", "terma.ts")
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	setUp(t, terma, "hook")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) || info.Mode().Perm() != 0o444 {
		t.Fatalf("an equivalent extension was rewritten: %v %v", info.ModTime(), info.Mode())
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), link) {
		t.Fatal("the extension lost the spelling it had")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	setUp(t, filepath.Join(t.TempDir(), "other"), "hook")
	if data, _ := os.ReadFile(path); strings.Contains(string(data), link) {
		t.Fatal("an extension for another terma was left in place")
	}
}

func TestRefreshKeepsVersion2AndFixesItsCommands(t *testing.T) {
	self, err := procinfo.AbsExecutable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		hook func(terma string) string
		want func(terma string) string
	}{
		{"a live terma", func(terma string) string { return terma }, func(terma string) string { return terma }},
		{"a bare terma coach on PATH", func(string) string { return "terma" }, func(string) string { return "terma" }},
		{"a terma that is gone", func(terma string) string { return terma + "-gone" }, func(string) string { return self }},
		{"a Nix store terma", func(string) string { return "/nix/store/0000-terma/bin/terma" }, func(string) string { return self }},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, terma := relayIn(t)
			t.Setenv("PATH", filepath.Dir(terma)+string(os.PathListSeparator)+os.Getenv("PATH"))
			hook := c.hook(terma)
			path := filepath.Join(dir, "extensions", "terma.ts")
			if _, err := writeExtension(path, relayExtension(relayConfigFor(hook))); err != nil {
				t.Fatal(err)
			}
			if _, _, err := (Agent{}).RefreshMachine(); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(path)
			cfg, ok := readExtensionConfig(data)
			if !ok || cfg.Version != 2 {
				t.Fatalf("refresh left %+v, %v", cfg, ok)
			}
			want := c.want(terma)
			if cfg.HookCommand[0] != want || cfg.AuthCommand[0] != want || len(cfg.Headers) != 0 {
				t.Errorf("refresh left hook %v, auth %v, headers %v; want %s", cfg.HookCommand, cfg.AuthCommand, cfg.Headers, want)
			}
		})
	}
}

func TestRefreshNeverMovesVersion1ToTheToken(t *testing.T) {
	dir, terma := relayIn(t)
	path := filepath.Join(dir, "extensions", "terma.ts")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	direct := strings.Replace(v1Extension(terma), "http://127.0.0.1:43180", "http://127.0.0.1:4318", 1)
	if err := os.WriteFile(path, []byte(direct), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (Agent{}).RefreshMachine(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	cfg, ok := readExtensionConfig(data)
	if !ok || cfg.Version != 1 || len(cfg.AuthCommand) != 0 || cfg.Headers["Authorization"] != "Bearer tok" || cfg.Endpoint != "http://127.0.0.1:4318" {
		t.Fatalf("refresh changed a direct-collector extension: %+v", cfg)
	}
}

func TestRelayProblemNamesTheAuthCommand(t *testing.T) {
	dir, terma := relayIn(t)
	path := filepath.Join(dir, "extensions", "terma.ts")
	for _, c := range []struct {
		auth, want string
	}{
		{"/nix/store/0000-terma/bin/terma", "Nix store"},
		{terma + "-gone", "not there or cannot be run"},
	} {
		cfg := relayExtension(relayConfigFor(terma))
		cfg.AuthCommand[0] = c.auth
		if _, err := writeExtension(path, cfg); err != nil {
			t.Fatal(err)
		}
		if detail, _, problem := (Agent{}).RelayProblem(relayAddr); !problem || !strings.Contains(detail, c.want) {
			t.Errorf("auth command %s: problem %v %q", c.auth, problem, detail)
		}
	}
}

func TestSetupLeavesThePrintedExtensionAlone(t *testing.T) {
	dir, terma := relayIn(t)
	t.Setenv("PATH", filepath.Dir(terma)+string(os.PathListSeparator)+os.Getenv("PATH"))
	c, err := Agent{}.DeclarativeConfig(agents.DeclarativeRequest{Terma: "terma", Endpoint: "http://" + relayAddr})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "extensions", "terma.ts")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(c.Files[0].Content), 0o444); err != nil {
		t.Fatal(err)
	}
	setUp(t, terma, "hook")
	if data, _ := os.ReadFile(path); string(data) != c.Files[0].Content {
		t.Fatal("setup rewrote the printed extension")
	}
	if detail, _, problem := (Agent{}).RelayProblem(relayAddr); problem {
		t.Fatalf("doctor reports %q for the printed extension", detail)
	}
}

func TestSetupRepairsAGroupWritableExtension(t *testing.T) {
	dir, terma := relayIn(t)
	t.Setenv("PATH", filepath.Dir(terma)+string(os.PathListSeparator)+os.Getenv("PATH"))
	c, err := Agent{}.DeclarativeConfig(agents.DeclarativeRequest{Terma: "terma", Endpoint: "http://" + relayAddr})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "extensions", "terma.ts")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(c.Files[0].Content), 0o664); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o664); err != nil {
		t.Fatal(err)
	}
	setUp(t, terma, "hook")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("a group-writable extension was left %v", info.Mode())
	}
	if data, _ := os.ReadFile(path); string(data) != c.Files[0].Content {
		t.Fatal("repairing the mode rewrote the printed extension")
	}
}
