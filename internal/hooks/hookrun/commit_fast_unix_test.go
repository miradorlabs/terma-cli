//go:build unix

package hookrun

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func TestPostCommitLoadsOnlyStampedManifests(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	root := hookruntest.InitRepo(t)
	ctx := context.Background()
	now := time.Now()
	sp, err := hookruntest.OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := Env{
		StateDir: stateDir,
		Now:      now,
		Cwd:      root,
		Policy:   hookruntest.Admitting(root),
		Spool:    sp,
		Version:  "test",
	}
	r, err := env.Repo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Store.Touch(session.Session{ID: "stamped-1", Tool: "claude-code", ToolVersion: "2.0.0"}, []string{"a.go"}, now); err != nil {
		t.Fatal(err)
	}
	storeDir, err := project.StoreDir(stateDir, r.Root, r.GitDir)
	if err != nil {
		t.Fatal(err)
	}
	otherDir := filepath.Join(storeDir, "manifests", "other-tool")
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(otherDir, "unrelated.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	hookruntest.WriteFile(t, root, "a.go", "package a\n")
	if _, err := gitx.Git(ctx, root, "add", "a.go"); err != nil {
		t.Fatal(err)
	}
	msg := "feat: targeted load\n\nAgent-Session-Id: stamped-1\nAgent-Tool: claude-code/2.0.0\n"
	if _, err := gitx.Git(ctx, root, "commit", "-m", msg); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- PostCommit(ctx, env)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		f, _ := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if f != nil {
			_ = f.Close()
		}
		t.Fatal("PostCommit blocked on unrelated manifest FIFO instead of targeted LoadKey")
	}

	attrs := commitEvent(t, sp)
	stats := fileStats(t, attrs)
	if len(stats) != 1 || stats[0]["session_id"] != "stamped-1" || stats[0]["agent"] != "claude-code" {
		t.Fatalf("file stats = %+v, want a.go owned by stamped-1", stats)
	}
}

func TestPrepareCommitMsgSkipsGitWhenNoRecentManifests(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, r *Repo, storeDir string, now time.Time)
	}{
		{
			name:  "empty store",
			setup: func(*testing.T, *Repo, string, time.Time) {},
		},
		{
			name: "empty tool dir and owner-only file",
			setup: func(t *testing.T, _ *Repo, storeDir string, _ time.Time) {
				dir := filepath.Join(storeDir, "manifests", "claude-code")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "stale.owner"), []byte(`"aaaaaaaaaaaaaaaa"`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "expired manifests only",
			setup: func(t *testing.T, r *Repo, storeDir string, now time.Time) {
				old := now.Add(-ManifestRetention - time.Hour)
				if err := r.Store.Touch(session.Session{ID: "old-1", Tool: "claude-code"}, []string{"a.go"}, old); err != nil {
					t.Fatal(err)
				}
				p := filepath.Join(storeDir, "manifests", "claude-code", "old-1.json")
				if err := os.Chtimes(p, old, old); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			root := hookruntest.InitRepo(t)
			ctx := context.Background()
			now := time.Now()
			hookruntest.WriteFile(t, root, "a.go", "package a\n")
			if _, err := gitx.Git(ctx, root, "add", "a.go"); err != nil {
				t.Fatal(err)
			}
			msgPath := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
			if err := os.WriteFile(msgPath, []byte("feat: manual commit\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			env := Env{
				StateDir: stateDir,
				Now:      now,
				Cwd:      root,
				Policy:   hookruntest.Admitting(root),
				Args:     []string{msgPath, "message"},
				Version:  "test",
			}
			r, err := env.Repo(ctx)
			if err != nil {
				t.Fatal(err)
			}
			storeDir, err := project.StoreDir(stateDir, r.Root, r.GitDir)
			if err != nil {
				t.Fatal(err)
			}
			tc.setup(t, r, storeDir, now)

			fakeBin := t.TempDir()
			sentinel := filepath.Join(fakeBin, "git-was-invoked")
			script := "#!/bin/sh\nprintf called > '" + sentinel + "'\nexit 0\n"
			if err := os.WriteFile(filepath.Join(fakeBin, "git"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", fakeBin)
			if err := PrepareCommitMsg(ctx, env); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(sentinel); err == nil {
				t.Fatalf("%s: PrepareCommitMsg spawned git unexpectedly", tc.name)
			}
			got, err := os.ReadFile(msgPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != "feat: manual commit\n" {
				t.Fatalf("%s: message changed unexpectedly: %q", tc.name, got)
			}
		})
	}
}
