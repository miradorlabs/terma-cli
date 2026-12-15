//go:build unix

package hookrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"github.com/miradorlabs/terma-cli/internal/trailer"
)

func TestPrepareCommitMsgSpawnsAtMostOneGitSubprocess(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not on PATH")
	}
	root := hookruntest.InitRepo(t)
	stateDir := t.TempDir()
	sp, err := hookruntest.OpenSpool(filepath.Join(stateDir, spool.Dir))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	store := hookruntest.Store(t, root)
	sess := session.Session{ID: codexSession, Tool: "codex", ToolVersion: "0.160.1"}
	if err := store.Touch(sess, []string{"src/a.go"}, now); err != nil {
		t.Fatal(err)
	}
	hookruntest.WriteFile(t, root, "src/a.go", "package a\n")
	if _, err := gitx.Git(context.Background(), root, "add", "src/a.go"); err != nil {
		t.Fatal(err)
	}

	shimDir := t.TempDir()
	countFile := filepath.Join(shimDir, "git-calls")
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("GIT_CALLS", countFile)
	wrapper := `#!/bin/sh
echo x >> "$GIT_CALLS"
exec "$REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	msgPath := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	if err := os.WriteFile(msgPath, []byte("feat: budget check\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := Env{
		StateDir: stateDir,
		Now:      now,
		Cwd:      root,
		Policy:   hookruntest.Admitting(root),
		Args:     []string{msgPath, "message"},
		Spool:    sp,
		Project:  hookruntest.ProjectID,
	}
	if err := PrepareCommitMsg(context.Background(), env); err != nil {
		t.Fatalf("PrepareCommitMsg: %v", err)
	}
	stamped, err := os.ReadFile(msgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stamped), trailer.KeySessionID+": "+codexSession) {
		t.Fatalf("PrepareCommitMsg did not stamp %s (budget check must exercise the stamping path):\n%s", trailer.KeySessionID, stamped)
	}
	raw, err := os.ReadFile(countFile)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	calls := len(strings.Fields(string(raw)))
	if calls > 1 {
		t.Fatalf("PrepareCommitMsg spawned %d git subprocesses; budget is at most 1", calls)
	}
}
