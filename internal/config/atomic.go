package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	if mode, ok := holds(path, data); ok && sameMode(mode, perm) {
		return nil
	}
	return writeFileAtomic(path, data, perm, true)
}

func sameMode(have, want os.FileMode) bool {
	if runtime.GOOS == "windows" {
		return have&0o200 == want&0o200
	}
	return have == want
}

func holds(path string, data []byte) (os.FileMode, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(data)) {
		return 0, false
	}
	current, err := os.ReadFile(path)
	return info.Mode(), err == nil && bytes.Equal(current, data)
}

func WriteFileAtomicNoSync(path string, data []byte, perm os.FileMode) error {
	return writeFileAtomic(path, data, perm, false)
}

func ResolveWritePath(path string) (writePath string, symlinked bool, err error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			target, readErr := os.Readlink(path)
			if readErr != nil {
				target = "its target"
			}
			return "", true, fmt.Errorf(
				"%s is a symlink to %s, which does not exist — restore it or replace the link, then retry",
				path, target)
		}
		return resolved, true, nil
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, false, nil
	}
	return path, false, nil
}

const TempPrefix = ".tmp-"

func writeFileAtomic(path string, data []byte, perm os.FileMode, durable bool) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, TempPrefix+"*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if durable {
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return fmt.Errorf("sync temp file: %w", err)
		}
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	if !durable {
		return nil
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func WriteJSON(path string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return WriteFileAtomic(path, append(data, '\n'), perm)
}
