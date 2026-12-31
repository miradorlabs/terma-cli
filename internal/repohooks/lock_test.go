package repohooks

import (
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

func TestInstallDoesNotWaitForAnotherRepositorysInstall(t *testing.T) {
	_, busy := scratch(t)
	_, gitDir := initRepo(t, t.TempDir())
	stateDir := t.TempDir()
	err := flock.Locked(lockPath(stateDir, busy), lockWait, func() error {
		_, err := Install(stateDir, terma, gitDir)
		return err
	})
	if err != nil {
		t.Fatalf("Install beside another repository's install: %v", err)
	}
	if installed, _ := Installed(gitDir); !installed {
		t.Fatal("the hooks are missing, so this repository's next commit goes unstamped")
	}
}

func TestWorktreesOfOneRepositoryInstallOneAtATime(t *testing.T) {
	root, gitDir := scratch(t)
	const mine = "#!/bin/sh\necho mine\n"
	for _, name := range names {
		writeExec(t, hookPath(gitDir, name), mine)
	}
	git(t, root, "commit", "-q", "--no-verify", "--allow-empty", "-m", "init")
	gitDirs := []string{gitDir}
	for i := range 4 {
		wt := filepath.Join(t.TempDir(), "wt"+strconv.Itoa(i))
		git(t, root, "worktree", "add", "-q", "--detach", wt)
		gitDirs = append(gitDirs, filepath.Join(gitDir, "worktrees", filepath.Base(wt)))
	}
	stateDir := t.TempDir()
	var wg sync.WaitGroup
	for _, dir := range gitDirs {
		wg.Go(func() {
			if _, err := Install(stateDir, terma, dir); err != nil {
				t.Errorf("Install(%s): %v", dir, err)
			}
		})
	}
	wg.Wait()
	for _, name := range names {
		if got := readFile(t, hookPath(gitDir, name+preTermaSuffix)); got != mine {
			t.Errorf("%s: the developer's own hook was lost:\n%s", name, got)
		}
	}
	left, err := os.ReadDir(filepath.Dir(lockPath(stateDir, gitDir)))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range left {
		t.Errorf("%s was left behind", e.Name())
	}
}

func TestRepositoriesThatShareAHooksFolderInstallOneAtATime(t *testing.T) {
	shared := t.TempDir()
	var gitDirs []string
	for range 2 {
		_, gitDir := initRepo(t, t.TempDir())
		if err := os.RemoveAll(filepath.Join(gitDir, hooksDir)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(shared, filepath.Join(gitDir, hooksDir)); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
		gitDirs = append(gitDirs, gitDir)
	}
	const mine = "#!/bin/sh\necho mine\n"
	shareds := []string{"prepare-commit-msg", "post-commit", prePush}
	stateDir := t.TempDir()
	for range 40 {
		for _, name := range shareds {
			writeExec(t, filepath.Join(shared, name), mine)
			_ = os.Remove(filepath.Join(shared, name+preTermaSuffix))
		}
		var wg sync.WaitGroup
		for _, dir := range gitDirs {
			wg.Go(func() {
				if _, err := Install(stateDir, terma, dir); err != nil {
					t.Errorf("Install(%s): %v", dir, err)
				}
			})
		}
		wg.Wait()
		for _, name := range shareds {
			if got := readFile(t, filepath.Join(shared, name+preTermaSuffix)); got != mine {
				t.Fatalf("%s: the developer's own hook was lost:\n%s", name, got)
			}
		}
	}
}
