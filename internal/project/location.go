package project

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/gitx"
)

func Locate(ctx context.Context, dir string) (root, gitDir string, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", err
	}
	root, gitDir, err = gitx.Locate(ctx, dir)
	if err == nil {
		return root, gitDir, nil
	}
	if !errors.Is(err, gitx.ErrNotRepo) {
		if !errors.Is(err, exec.ErrNotFound) {
			return "", "", err
		}
		if _, _, found := gitx.LocateFS(dir); found {
			return "", "", err
		}
	}
	for cur := dir; ; cur = filepath.Dir(cur) {
		if _, statErr := os.Lstat(filepath.Join(cur, ".git")); statErr == nil {
			return "", "", fmt.Errorf("cannot locate Git worktree at %s: %w", cur, err)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", "", statErr
		}
		if filepath.Dir(cur) == cur {
			break
		}
	}
	return dir, "", nil
}

const WorkspacesDir = "workspaces"

const GitStoreDir = "terma"

func StoreDir(termaState, root, gitDir string) (string, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	private := filepath.Join(termaState, WorkspacesDir, fmt.Sprintf("%x", sha256.Sum256([]byte(root))))
	if gitDir == "" {
		return private, nil
	}
	info, err := os.Stat(private)
	if errors.Is(err, os.ErrNotExist) {
		return filepath.Join(gitDir, GitStoreDir), nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace session state is not a directory: %s", private)
	}
	return private, nil
}

func CheckEscape(relative string) error {
	if filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(filepath.Clean(relative), ".."+string(filepath.Separator)) {
		return fmt.Errorf("path leaves its directory: %s", relative)
	}
	return nil
}

func CheckPath(root, relative string) error {
	if err := CheckEscape(relative); err != nil {
		return err
	}
	path := root
	for _, part := range strings.Split(filepath.Clean(relative), string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to modify symlinked configuration: %s", path)
		}
	}
	return nil
}
