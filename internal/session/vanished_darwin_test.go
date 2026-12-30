package session

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestAFolderRemovedUnderMkdirIsMadeAgain(t *testing.T) {
	t.Cleanup(func() { mkdirAll = os.MkdirAll })
	for failing := range 3 {
		calls := 0
		mkdirAll = func(name string, perm fs.FileMode) error {
			if calls++; calls == failing+1 {
				return &fs.PathError{Op: "mkdir", Path: name, Err: syscall.EINVAL}
			}
			return os.MkdirAll(name, perm)
		}
		s := Open(filepath.Join(t.TempDir(), "store"))
		if err := s.Touch(Session{ID: "s1", Tool: "codex"}, []string{"a.go"}, time.Now()); err != nil {
			t.Errorf("mkdir %d met a folder being removed: %v", failing+1, err)
		}
		if calls <= failing+1 {
			t.Errorf("mkdir %d was not tried again (%d calls)", failing+1, calls)
		}
		if ms, err := s.Manifests(); err != nil || len(ms) != 1 || ms[0].Files["a.go"].IsZero() {
			t.Errorf("mkdir %d: manifests %+v, %v; want a.go", failing+1, ms, err)
		}
	}
}

func TestAFolderThatCannotBeMadeIsReported(t *testing.T) {
	t.Cleanup(func() { mkdirAll = os.MkdirAll })
	calls := 0
	mkdirAll = func(string, fs.FileMode) error { calls++; return syscall.EINVAL }
	err := Open(filepath.Join(t.TempDir(), "store")).Touch(Session{ID: "s1", Tool: "codex"}, []string{"a.go"}, time.Now())
	if !errors.Is(err, syscall.EINVAL) || calls > writeAttempts {
		t.Errorf("err = %v after %d tries, want the error after a few", err, calls)
	}
}
