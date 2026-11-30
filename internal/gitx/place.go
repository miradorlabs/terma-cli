package gitx

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type Place int

const (
	Unplaced Place = iota
	NoCheckout
	InCheckout
)

func ResolveFolderFS(path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	resolved, ok := resolveFS(path)
	if !ok {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", false
	}
	if !info.IsDir() {
		resolved = filepath.Dir(resolved)
	}
	return resolved, true
}

func resolveFS(path string) (string, bool) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, true
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..") {
		return "", false
	}
	for cur := filepath.Clean(path); ; cur = filepath.Dir(cur) {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return resolved, true
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(cur) == cur {
			return "", false
		}
		if _, err := os.Lstat(cur); !errors.Is(err, os.ErrNotExist) {
			return "", false
		}
	}
}

func PlaceFolderFS(dir string) (root, gitDir string, place Place) {
	if os.Getenv("GIT_DIR") != "" || !filepath.IsAbs(dir) {
		return "", "", Unplaced
	}
	for cur := filepath.Clean(dir); ; cur = filepath.Dir(cur) {
		_, err := os.Lstat(filepath.Join(cur, ".git"))
		if err == nil {
			root, gitDir, found := LocateFS(cur)
			if !found || root != cur {
				return "", "", Unplaced
			}
			return root, gitDir, InCheckout
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", "", Unplaced
		}
		if filepath.Dir(cur) == cur {
			return "", "", NoCheckout
		}
	}
}
