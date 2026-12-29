package flock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestLockExcludesAndReleases(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "x.lock")
	unlock, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(path); err == nil || !IsBusy(err) {
		t.Fatalf("a held lock was taken twice, or not reported busy: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := Lock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Lock on a held lock returned %v, want the context's deadline", err)
	}
	unlock()
	again, err := Lock(context.Background(), path)
	if err != nil {
		t.Fatalf("a released lock could not be taken: %v", err)
	}
	again()
}

func TestLongWaitCatchesReleaseJustBeforeDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	synctest.Test(t, func(t *testing.T) {
		unlock, err := TryLock(path)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		time.AfterFunc(497*time.Millisecond, unlock)
		again, err := Lock(ctx, path)
		if err != nil {
			t.Fatalf("missed release before deadline: %v", err)
		}
		again()
	})
}

func TestAFreeLockIsTakenHoweverLongItsFileTookToOpen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "x.lock")
	unlock, err := Lock(slowOpen{path}, path)
	if err != nil {
		t.Fatalf("a free lock was not taken: %v", err)
	}
	unlock()
}

type slowOpen struct{ path string }

func (slowOpen) Deadline() (time.Time, bool) { return time.Time{}, false }
func (slowOpen) Done() <-chan struct{}       { return nil }
func (slowOpen) Value(any) any               { return nil }
func (c slowOpen) Err() error {
	if _, err := os.Stat(c.path); err == nil {
		return context.DeadlineExceeded
	}
	return nil
}

func TestLockedRemovesTheLockOfADeletedFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	write := func() error { return os.WriteFile(path, []byte("{}"), 0o600) }
	if err := Locked(path, time.Second, write); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".lock"); err != nil {
		t.Fatalf("a kept record lost its lock: %v", err)
	}
	if err := Locked(path, time.Second, func() error { return os.Remove(path) }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".lock"); !os.IsNotExist(err) {
		t.Fatalf("a deleted record left its lock: %v", err)
	}
}

func TestRemoveDeletesAHeldLockAndFreesIt(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "x.lock")
	unlock, err := Lock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	Remove(path, unlock)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the lock file survived Remove: %v", err)
	}
	again, err := TryLock(path)
	if err != nil {
		t.Fatalf("the lock was not released: %v", err)
	}
	again()
}

func TestLockedSurvivesItsLockBeingRemovedUnderIt(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "never-written")
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 50 {
				if err := Locked(path, 5*time.Second, func() error { return nil }); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}
