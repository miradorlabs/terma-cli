package codex

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

// Only the exact line terma wrote is terma's: its words can be another program's arguments.
func TestADevelopersNotifierWithTermasWordsStays(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	path := filepath.Join(home, "config.toml")
	const mine = "notify = [\"my-handler\", \"terma\", \"codex-notify\"]\n"
	if err := os.WriteFile(path, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	c := exporter{dir: t.TempDir()}
	if changed, err := c.removeNotify(); err != nil || changed {
		t.Fatalf("remove: %v, %v", changed, err)
	}
	if data, _ := os.ReadFile(path); string(data) != mine {
		t.Errorf("config became %q", data)
	}
}

// The displaced notifier is found by any path to the config.
func TestRemoveNotifyThroughALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	home, dir := t.TempDir(), t.TempDir()
	path := filepath.Join(home, "config.toml")
	if err := os.WriteFile(path, []byte(termaNotifyLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recordDisplaced(t, dir, path, []string{"my-handler"})
	link := filepath.Join(t.TempDir(), "codex")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", link)
	if changed, err := (exporter{dir: dir}).removeNotify(); err != nil || !changed {
		t.Fatalf("remove: %v, %v", changed, err)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), "my-handler") {
		t.Errorf("the displaced notifier is not back: %q", data)
	}
	if rec, _, err := loadCodexNotifyRecord(dir); err != nil || len(rec.Chains) != 0 {
		t.Errorf("chains left: %v, %v", rec.Chains, err)
	}
}

// An exporter the developer pointed elsewhere stays theirs, without the relay's token.
func TestAnExporterPointedElsewhereLosesTheToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	a := Agent{ConfigDir: t.TempDir()}
	token := strings.Repeat("0123456789abcdef", 3)
	if _, err := a.ConfigureRelay(context.Background(), agents.RelayConfig{Endpoint: "http://127.0.0.1:43180", Token: token}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "config.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(data), "http://127.0.0.1:43180/v1/logs", "https://b.example/v1/logs", 1)
	if edited == string(data) {
		t.Fatalf("no logs endpoint to edit:\n%s", data)
	}
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.UnconfigureRelay(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !strings.Contains(string(after), "https://b.example/v1/logs") || strings.Contains(string(after), token) || strings.Contains(string(after), "43180") {
		t.Errorf("want b.example alone, without the token:\n%s", after)
	}
}
