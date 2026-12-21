package hookruntest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func HeadlessProbe(t testing.TB) func() bool {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake ps is a shell script")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "probed")
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\n: > '"+marker+"'\necho '1 zsh'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() bool {
		_, err := os.Stat(marker)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return err == nil
	}
}
