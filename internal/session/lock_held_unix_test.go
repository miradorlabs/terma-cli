//go:build unix

package session

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func filesOf(t *testing.T, store *Store) map[Key][]string {
	t.Helper()
	ms, err := store.Manifests()
	if err != nil {
		t.Fatal(err)
	}
	out := map[Key][]string{}
	for _, m := range ms {
		for f := range m.Files {
			out[m.Key()] = append(out[m.Key()], f)
		}
		slices.Sort(out[m.Key()])
	}
	return out
}

func TestConsumeWritesNothingWithoutTheLock(t *testing.T) {
	t.Parallel()
	store := patient(bound(Open(t.TempDir()), foldA))
	sess := Session{ID: "s1", Tool: "codex"}
	if err := store.Touch(sess, []string{"seed.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	held(t, store)
	hasty := bound(Open(store.dir), foldA)
	hasty.lockWait = time.Millisecond
	if err := hasty.Consume(sess.Key(), []string{"seed.go"}); !errors.Is(err, ErrBusy) {
		t.Errorf("consume while another process holds the lock: %v; want ErrBusy", err)
	}
	if got := filesOf(t, store)[sess.Key()]; !slices.Equal(got, []string{"seed.go"}) {
		t.Errorf("files after an unlocked consume: %v; want [seed.go]", got)
	}
}

func TestMergeWritesNothingWithoutTheLock(t *testing.T) {
	t.Parallel()
	store := patient(bound(Open(t.TempDir()), foldA))
	now := time.Now()
	child, parent := Session{ID: "child", Tool: "cursor"}, Session{ID: "parent", Tool: "cursor"}
	if err := store.Touch(child, []string{"child.go"}, now); err != nil {
		t.Fatal(err)
	}
	held(t, store)
	hasty := bound(Open(store.dir), foldA)
	hasty.lockWait = time.Millisecond
	if moved, err := hasty.Merge(child.ID, parent, now); !errors.Is(err, ErrBusy) || len(moved) != 0 {
		t.Errorf("merge while another process holds the lock: %v, %v; want ErrBusy", moved, err)
	}
	got := filesOf(t, store)
	if !slices.Equal(got[child.Key()], []string{"child.go"}) || len(got[parent.Key()]) != 0 {
		t.Errorf("files after an unlocked merge: %v; want child.go left in the child", got)
	}
}

func TestAContendedConsumeKeepsALockedTouch(t *testing.T) {
	t.Parallel()
	now := time.Now()
	sess := Session{ID: "s1", Tool: "codex"}
	for round := range 200 {
		dir := t.TempDir()
		steady := patient(bound(Open(dir), foldA))
		hasty := bound(Open(dir), foldA)
		hasty.lockWait = []time.Duration{time.Nanosecond, time.Millisecond}[round%2]
		if err := steady.Touch(sess, []string{"seed.go"}, now); err != nil {
			t.Fatal(err)
		}
		fresh := fmt.Sprintf("fresh-%d.go", round)
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := steady.Touch(sess, []string{fresh}, now.Add(time.Second)); err != nil {
				t.Errorf("touch: %v", err)
			}
		})
		wg.Go(func() {
			if err := hasty.Consume(sess.Key(), []string{"seed.go"}); err != nil && !errors.Is(err, ErrBusy) {
				t.Errorf("consume: %v", err)
			}
		})
		wg.Wait()
		if got := filesOf(t, steady)[sess.Key()]; !slices.Contains(got, fresh) {
			t.Fatalf("round %d: a consume that missed the lock lost the locked touch of %s: %v", round, fresh, got)
		}
	}
}

func TestAContendedMergeKeepsALockedTouch(t *testing.T) {
	t.Parallel()
	now := time.Now()
	child, parent := Session{ID: "child", Tool: "cursor"}, Session{ID: "parent", Tool: "cursor"}
	for round := range 200 {
		dir := t.TempDir()
		steady := patient(bound(Open(dir), foldA))
		hasty := bound(Open(dir), foldA)
		hasty.lockWait = []time.Duration{time.Nanosecond, time.Millisecond}[round%2]
		if err := steady.Touch(child, []string{"seed.go"}, now); err != nil {
			t.Fatal(err)
		}
		fresh := fmt.Sprintf("fresh-%d.go", round)
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := steady.Touch(child, []string{fresh}, now.Add(time.Second)); err != nil {
				t.Errorf("touch: %v", err)
			}
		})
		wg.Go(func() {
			if _, err := hasty.Merge(child.ID, parent, now); err != nil && !errors.Is(err, ErrBusy) {
				t.Errorf("merge: %v", err)
			}
		})
		wg.Wait()
		got := filesOf(t, steady)
		if !slices.Contains(got[child.Key()], fresh) && !slices.Contains(got[parent.Key()], fresh) {
			t.Fatalf("round %d: a merge that missed the lock lost the locked touch of %s: %v", round, fresh, got)
		}
	}
}

func TestConsumeAndMergeNameWhyTheLockFailed(t *testing.T) {
	t.Parallel()
	store := patient(bound(Open(t.TempDir()), foldA))
	sess := Session{ID: "s1", Tool: "codex"}
	if err := store.Touch(sess, []string{"seed.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(store.dir, lockFile)
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone", lockFile), lock); err != nil {
		t.Fatal(err)
	}
	if err := store.Consume(sess.Key(), []string{"seed.go"}); !errors.Is(err, ErrBusy) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("consume with an unopenable lock: %v; want ErrBusy naming the missing lock", err)
	}
	if _, err := store.Merge(sess.ID, Session{ID: "s2", Tool: "codex"}, time.Now()); !errors.Is(err, ErrBusy) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("merge with an unopenable lock: %v; want ErrBusy naming the missing lock", err)
	}
	hasty := bound(Open(t.TempDir()), foldA)
	hasty.lockWait = time.Millisecond
	held(t, hasty)
	if err := hasty.Consume(sess.Key(), nil); !errors.Is(err, ErrBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("consume while another process holds the lock: %v; want ErrBusy naming the timeout", err)
	}
}

func TestALockLostToARetiredStoreIsNotBusy(t *testing.T) {
	t.Parallel()
	gone := Open(filepath.Join(t.TempDir(), "store"))
	_, err := gone.lockOrBusy()
	if !errors.Is(err, ErrBusy) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("lock in a removed store: %v; want ErrBusy wrapping ENOENT", err)
	}
	if err := gone.unlessGone(err); err != nil {
		t.Errorf("consume or merge after the store was retired: %v; want nil", err)
	}
	if err := gone.unlessGone(fmt.Errorf("%w: %w", ErrBusy, context.DeadlineExceeded)); !errors.Is(err, ErrBusy) {
		t.Errorf("a timeout in a removed store: %v; want ErrBusy", err)
	}
}
