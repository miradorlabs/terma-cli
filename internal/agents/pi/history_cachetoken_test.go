package pi

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestPiForkParentIsInTheCacheTokenNotExtraPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Pi is not set up on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("PI_CONFIG_DIR", "")
	t.Setenv("XDG_DATA_HOME", "")
	dir := filepath.Join(home, ".pi", "agent", "sessions", "--w--")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(home, "elsewhere", "parent.jsonl")
	if err := os.MkdirAll(filepath.Dir(parent), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parent, []byte(`{"type":"session","id":"p"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "2026-11-27T15-00-00-000Z_fork-1.jsonl")
	header := `{"type":"session","version":3,"id":"fork-1","timestamp":"2026-11-27T15:00:00Z","cwd":"/w","parentSession":"` + parent + `"}` + "\n"
	if err := os.WriteFile(child, []byte(header+`{"type":"model_change","id":"m1","parentId":null,"provider":"p","modelId":"m"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token := func() agents.HistoryFile {
		t.Helper()
		files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if f.SessionID == "fork-1" {
				return f
			}
		}
		t.Fatal("fork not discovered")
		return agents.HistoryFile{}
	}
	first := token()
	if first.CacheToken == "" || len(first.ExtraPaths) != 0 {
		t.Fatalf("file = %+v, want a CacheToken and no ExtraPaths", first)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(parent, later, later); err != nil {
		t.Fatal(err)
	}
	touched := token()
	if touched.CacheToken == first.CacheToken {
		t.Error("editing the fork parent did not change the CacheToken")
	}
	if err := os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	gone := token()
	if gone.CacheToken == touched.CacheToken || gone.CacheToken == "" {
		t.Errorf("deleting the fork parent did not change the CacheToken: %q", gone.CacheToken)
	}
}

func TestHistoryEnvKeysCoverTheSessionRoots(t *testing.T) {
	var r agents.HistoryEnvReporter = Agent{}
	got := map[string]bool{}
	for _, k := range r.HistoryEnvKeys() {
		got[k] = true
	}
	for _, k := range []string{"PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"} {
		if !got[k] {
			t.Errorf("missing %s", k)
		}
	}
}
