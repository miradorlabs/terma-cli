//go:build unix

package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

func TestConcurrentTouchesKeepEveryFile(t *testing.T) {
	t.Parallel()
	store := patient(Open(t.TempDir()))
	sess := Session{ID: "sess-1", Tool: "codex"}
	const writers = 24

	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			if err := store.Touch(sess, []string{fmt.Sprintf("file-%02d.go", i)}, time.Now()); err != nil {
				t.Errorf("touch %d: %v", i, err)
			}
		})
	}
	wg.Wait()

	manifests, err := store.Manifests()
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 {
		t.Fatalf("manifests = %d, want 1", len(manifests))
	}
	if got := len(manifests[0].Files); got != writers {
		t.Fatalf("the manifest kept %d of %d files", got, writers)
	}
}

func TestConsumeAndPruneCreateNothing(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "terma")
	store := Open(dir)
	if err := store.Consume(Key{Tool: "codex", ID: "sess-1"}, []string{"a.go"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Prune(time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the state directory was created by a read path: %v", err)
	}
}

func TestANewSessionSurvivesTouchesOfTheOldOne(t *testing.T) {
	t.Parallel()
	for round := range 40 {
		store := patient(Open(t.TempDir()))
		older := Session{ID: "sess-old", Tool: "codex"}
		if err := store.SetActive(older); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				_ = store.Touch(older, []string{fmt.Sprintf("f-%d.go", i)}, time.Now())
			})
		}
		wg.Go(func() {
			if err := store.SetActive(Session{ID: "sess-new", Tool: "claude-code"}); err != nil {
				t.Errorf("set active: %v", err)
			}
		})
		wg.Wait()
		if active, _ := store.Active(time.Now(), 0); active == nil || active.ID != "sess-new" {
			t.Fatalf("round %d: the active session is %+v, want the newly announced one", round, active)
		}
	}
}

func TestPruneDoesNotWaitOnItsOwnLock(t *testing.T) {
	t.Parallel()
	store := Open(t.TempDir())
	long := time.Now().Add(-30 * 24 * time.Hour)
	if err := store.SetActive(Session{ID: "sess-stale", Tool: "codex", StartedAt: long, UpdatedAt: long}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := store.Prune(time.Now().Add(-24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > hookLockWait/2 {
		t.Fatalf("prune took %s: it waited on a lock it already held", elapsed)
	}
	if active, _ := store.Active(time.Now(), 0); active != nil {
		t.Fatalf("the stale active session survived the prune: %+v", active)
	}
}

func patient(s *Store) *Store {
	s.lockWait = time.Minute
	return s
}

func TestTouchGoesAheadWhenTheLockCannotBeHad(t *testing.T) {
	t.Parallel()
	store := Open(t.TempDir())
	store.lockWait = 40 * time.Millisecond
	if err := os.MkdirAll(store.dir, dirMode); err != nil {
		t.Fatal(err)
	}
	release, err := flock.Lock(context.Background(), filepath.Join(store.dir, lockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	start := time.Now()
	if err := store.Touch(Session{ID: "sess-1", Tool: "codex"}, []string{"a.go"}, time.Now()); err != nil {
		t.Fatalf("touch: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("touch waited %s on a lock it was never going to get", elapsed)
	}
	manifests, err := store.Manifests()
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || len(manifests[0].Files) != 1 {
		t.Fatalf("the write was lost with the lock: %+v", manifests)
	}
}

func TestConcurrentMergesAndTouchesLoseNothing(t *testing.T) {
	t.Parallel()
	store := patient(Open(t.TempDir()))
	parent := Session{ID: "conv-parent", Tool: "cursor"}
	const own, children = 12, 8
	now := time.Now()

	for j := range children {
		if err := store.Touch(Session{ID: fmt.Sprintf("conv-child-%d", j), Tool: "cursor"}, []string{fmt.Sprintf("child-%d.go", j)}, now); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range own {
		wg.Go(func() {
			if err := store.Touch(parent, []string{fmt.Sprintf("own-%02d.go", i)}, now); err != nil {
				t.Errorf("touch %d: %v", i, err)
			}
		})
	}
	for j := range children {
		wg.Go(func() {
			if _, err := store.Merge(fmt.Sprintf("conv-child-%d", j), parent, now); err != nil {
				t.Errorf("merge %d: %v", j, err)
			}
		})
	}
	wg.Wait()

	manifests, err := store.Manifests()
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || manifests[0].SessionID != parent.ID {
		t.Fatalf("manifests = %d, want only the parent's", len(manifests))
	}
	if got := len(manifests[0].Files); got != own+children {
		t.Fatalf("the parent's manifest kept %d of %d files", got, own+children)
	}
}

func TestContendedTouchesLoseNothing(t *testing.T) {
	t.Parallel()
	store := Open(t.TempDir())
	store.lockWait = time.Millisecond
	if err := os.MkdirAll(store.dir, dirMode); err != nil {
		t.Fatal(err)
	}
	release, err := flock.Lock(context.Background(), filepath.Join(store.dir, lockFile))
	if err != nil {
		t.Fatal(err)
	}
	sess := Session{ID: "sess-1", Tool: "codex"}
	const writers = 24
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			if err := store.Touch(sess, []string{fmt.Sprintf("file-%02d.go", i)}, time.Now()); err != nil {
				t.Errorf("touch %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	if got := fileCount(t, store); got != writers {
		t.Fatalf("contended touches kept %d of %d files", got, writers)
	}

	release()
	store.lockWait = time.Second
	if err := store.Touch(sess, []string{"last.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := fileCount(t, store); got != writers+1 {
		t.Fatalf("the fold kept %d of %d files", got, writers+1)
	}
	if deltas, _ := filepath.Glob(filepath.Join(store.dir, manifestsDir, "*", "*"+deltaExt)); len(deltas) != 0 {
		t.Fatalf("the locked touch left %d deltas", len(deltas))
	}
}

func TestConsumeAndPruneFoldDeltas(t *testing.T) {
	t.Parallel()
	store := Open(t.TempDir())
	long := time.Now().Add(-30 * 24 * time.Hour)
	sess := Session{ID: "sess-1", Tool: "codex"}
	if err := store.Touch(sess, []string{"a.go"}, long); err != nil {
		t.Fatal(err)
	}
	if err := store.writeDelta(&Manifest{SessionID: sess.ID, Tool: "codex", StartedAt: long, UpdatedAt: long, Files: map[string]time.Time{"b.go": long, "c.go": long}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Consume(sess.Key(), []string{"b.go"}); err != nil {
		t.Fatal(err)
	}
	manifests, err := store.Manifests()
	if err != nil || len(manifests) != 1 || len(manifests[0].Files) != 2 || !manifests[0].Files["c.go"].Equal(long) {
		t.Fatalf("after consume: %+v, %v", manifests, err)
	}
	if err := store.writeDelta(&Manifest{SessionID: sess.ID, StartedAt: long, UpdatedAt: long, Files: map[string]time.Time{"d.go": long}}); err != nil {
		t.Fatal(err)
	}
	if n, err := store.Prune(time.Now().Add(-24 * time.Hour)); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	if manifests, _ := store.Manifests(); len(manifests) != 0 {
		t.Fatalf("a pruned session came back: %+v", manifests)
	}
}

func fileCount(t *testing.T, store *Store) int {
	t.Helper()
	manifests, err := store.Manifests()
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 {
		t.Fatalf("manifests = %d, want 1", len(manifests))
	}
	return len(manifests[0].Files)
}

func TestMixedLockedAndContendedWritersLoseNothing(t *testing.T) {
	t.Parallel()
	for round := range 20 {
		dir := t.TempDir()
		steady := patient(Open(dir))
		hasty := Open(dir)
		hasty.lockWait = time.Microsecond
		sess := Session{ID: "sess-1", Tool: "codex"}
		const writers = 32
		var wg sync.WaitGroup
		for i := range writers {
			store := steady
			if i%2 == 1 {
				store = hasty
			}
			wg.Go(func() {
				if err := store.Touch(sess, []string{fmt.Sprintf("file-%02d.go", i)}, time.Now()); err != nil {
					t.Errorf("touch %d: %v", i, err)
				}
			})
		}
		for range 4 {
			wg.Go(func() {
				if err := steady.Consume(sess.Key(), []string{"never-touched.go"}); err != nil {
					t.Errorf("consume: %v", err)
				}
			})
		}
		wg.Wait()
		if got := fileCount(t, steady); got != writers {
			t.Fatalf("round %d: kept %d of %d files", round, got, writers)
		}
	}
}

func TestMergeFoldsDeltasOfBothSessions(t *testing.T) {
	t.Parallel()
	store := Open(t.TempDir())
	now := time.Now()
	child, parent := Session{ID: "conv-child", Tool: "cursor"}, Session{ID: "conv-parent", Tool: "cursor"}
	if err := store.Touch(child, []string{"child.go"}, now); err != nil {
		t.Fatal(err)
	}
	for _, d := range []*Manifest{
		{SessionID: child.ID, Tool: "cursor", StartedAt: now, UpdatedAt: now, Files: map[string]time.Time{"child-late.go": now}},
		{SessionID: parent.ID, Tool: "cursor", StartedAt: now, UpdatedAt: now, Files: map[string]time.Time{"parent.go": now}},
	} {
		if err := store.writeDelta(d); err != nil {
			t.Fatal(err)
		}
	}
	moved, err := store.Merge(child.ID, parent, now)
	if err != nil || len(moved) != 2 {
		t.Fatalf("merge moved %v, %v", moved, err)
	}
	manifests, err := store.Manifests()
	if err != nil || len(manifests) != 1 || manifests[0].SessionID != parent.ID {
		t.Fatalf("manifests = %+v, %v", manifests, err)
	}
	for _, f := range []string{"child.go", "child-late.go", "parent.go"} {
		if _, ok := manifests[0].Files[f]; !ok {
			t.Errorf("the merged manifest lost %s: %v", f, manifests[0].Files)
		}
	}
	if deltas, _ := filepath.Glob(filepath.Join(store.dir, manifestsDir, "*", "*"+deltaExt)); len(deltas) != 0 {
		t.Fatalf("the merge left %d deltas", len(deltas))
	}
}

func TestASessionKnownOnlyByDeltasIsAttributed(t *testing.T) {
	t.Parallel()
	store := Open(t.TempDir())
	store.lockWait = time.Millisecond
	if err := os.MkdirAll(store.dir, dirMode); err != nil {
		t.Fatal(err)
	}
	release, err := flock.Lock(context.Background(), filepath.Join(store.dir, lockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := store.Touch(Session{ID: "sess-1", Tool: "codex", ToolVersion: "0.158.0"}, []string{"a.go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(store.manifestPath(Key{Tool: "codex", ID: "sess-1"})); !os.IsNotExist(err) {
		t.Fatalf("a contended touch wrote the manifest itself: %v", err)
	}
	manifests, err := store.Manifests()
	if err != nil {
		t.Fatal(err)
	}
	got := Attribute([]string{"a.go", "b.go"}, manifests)
	if len(got) != 1 || got[0].SessionID != "sess-1" || got[0].Tool != "codex/0.158.0" || len(got[0].Files) != 1 {
		t.Fatalf("attribution = %+v", got)
	}
}

func TestParkDuringUnparkKeepsTheRecord(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "terma")
	draining, parking, competing := Open(dir), Open(dir), Open(dir)
	if err := draining.Park("events", []byte("A\n")); err != nil {
		t.Fatal(err)
	}
	unpark := func(s *Store, during func()) string {
		t.Helper()
		var got []byte
		if err := s.Unpark("events", func(lines []byte) error {
			got = lines
			if during != nil {
				during()
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	first := unpark(draining, func() {
		if err := parking.Park("events", []byte("B\n")); err != nil {
			t.Errorf("parking B while A drains: %v", err)
		}
		if got := unpark(competing, nil); got != "" {
			t.Errorf("a drainer without the store unparked %q", got)
		}
	})
	if first != "A\n" {
		t.Fatalf("first drain = %q, want A", first)
	}
	if second := unpark(draining, nil); second != "B\n" {
		t.Fatalf("second drain = %q, want B, parked while A drained", second)
	}
	if third := unpark(draining, nil); third != "" {
		t.Fatalf("third drain = %q, want nothing left", third)
	}
}
