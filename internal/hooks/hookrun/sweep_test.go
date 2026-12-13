package hookrun

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func TestSweepAgesOutHookStateAndWorkspaces(t *testing.T) {
	t.Parallel()
	config := t.TempDir()
	now := time.Now()
	old := now.Add(-15 * 24 * time.Hour)

	write := func(rel string, at time.Time) {
		t.Helper()
		path := filepath.Join(config, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("turns/old.json", old)
	write("turns/old.json.lock", old)
	write("funding/orphan.json.lock", old)
	write("funding/"+".tmp-123", old)
	write("turns/live.json", now)
	write("turns/live.json.lock", old)
	write(AgentStateDir("grok", "skills")+"/old.json", old)
	write(AgentStateDir("grok", "skills")+"/old.json.lock", old)
	write(AgentStateDir("grok", "skills")+"/live.json", now)
	write(AgentStateDir("omp", "context-observations")+"/old.json", old)
	write(AgentStateDir("omp", "context-observations")+"/.tmp-456", old)

	store := func(name string, at time.Time) string {
		t.Helper()
		root := filepath.Join(config, project.WorkspacesDir, name)
		sess := session.Session{ID: "s-" + name, Tool: "agent", StartedAt: at, UpdatedAt: at}
		if err := session.Open(root).Touch(sess, []string{"a.go"}, at); err != nil {
			t.Fatal(err)
		}
		lock := filepath.Join(root, "store.lock")
		if err := os.Chtimes(lock, old, old); err != nil {
			t.Fatal(err)
		}
		return root
	}
	stale := store("stale", old)
	write(project.WorkspacesDir+"/stale/manifests/agent/"+".tmp-1", old)
	fresh := store("fresh", now)
	write(project.WorkspacesDir+"/new/store.lock", now)

	Sweep(config, now)

	var left []string
	_ = filepath.WalkDir(config, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(config, path)
			left = append(left, filepath.ToSlash(rel))
		}
		return nil
	})
	want := []string{
		AgentsDir + "/grok/skills/live.json",
		"turns/live.json",
		"turns/live.json.lock",
		project.WorkspacesDir + "/fresh/manifests/agent/s-fresh.json",
		project.WorkspacesDir + "/fresh/manifests/agent/s-fresh.owner",
		project.WorkspacesDir + "/fresh/store.lock",
		project.WorkspacesDir + "/new/store.lock",
	}
	if !slices.Equal(left, want) {
		t.Errorf("after the sweep:\n got %q\nwant %q", left, want)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the stale workspace's directory survived: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("the fresh workspace went: %v", err)
	}
}

func TestSweepIgnoresSymlinkedAgentStateDirs(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	outside := t.TempDir()
	now := time.Now()
	old := now.Add(-15 * 24 * time.Hour)

	writeOld := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	flatTarget := filepath.Join(outside, "keep.json")
	nestedTarget := filepath.Join(outside, "grok", "skills", "keep.json")
	writeOld(flatTarget)
	writeOld(nestedTarget)

	agentDir := filepath.Join(stateDir, AgentsDir, "grok")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(agentDir, "linked")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable on windows: %v", err)
		}
		t.Fatal(err)
	}
	Sweep(stateDir, now)
	for _, target := range []string{flatTarget, nestedTarget} {
		if _, err := os.Stat(target); err != nil {
			t.Errorf("sweep followed a symlinked agent state dir and removed %s: %v", target, err)
		}
	}

	rootLinkState := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(rootLinkState, AgentsDir)); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable on windows: %v", err)
		}
		t.Fatal(err)
	}
	Sweep(rootLinkState, now)
	for _, target := range []string{flatTarget, nestedTarget} {
		if _, err := os.Stat(target); err != nil {
			t.Errorf("sweep followed a symlinked agents root and removed %s: %v", target, err)
		}
	}
}
