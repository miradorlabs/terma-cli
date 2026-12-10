//go:build unix

package session

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
)

func TestAParkThatMissesTheLockSurvivesARetire(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.MkdirAll(dir, dirMode); err != nil {
		t.Fatal(err)
	}
	unlock, held := Open(dir).acquire()
	if !held {
		t.Fatal("the retiring store could not take its own lock")
	}
	parker := Open(dir)
	parker.lockWait = time.Millisecond
	parker.afterMiss = func() {
		flock.Remove(filepath.Join(dir, lockFile), unlock)
		if err := os.Remove(dir); err != nil {
			t.Errorf("retire's rmdir: %v", err)
		}
	}
	if err := parker.Park("events", []byte("one\n")); err != nil {
		t.Fatalf("park racing a retire: %v; want nil", err)
	}
	var got []byte
	if err := Open(dir).Unpark("events", func(lines []byte) error { got = lines; return nil }); err != nil {
		t.Fatal(err)
	}
	if string(got) != "one\n" {
		t.Errorf("unparked %q after the retire; want %q", got, "one\n")
	}
}

func TestWritesRacingRetireAreAllKept(t *testing.T) {
	t.Parallel()
	const rounds, parkers = 1500, 3
	dir := filepath.Join(t.TempDir(), "store")
	for round := range rounds {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, dirMode); err != nil {
			t.Fatal(err)
		}
		lock := filepath.Join(dir, lockFile)
		if err := os.WriteFile(lock, nil, fileMode); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(lock, old, old); err != nil {
			t.Fatal(err)
		}
		retiring := Open(dir)
		retiring.lockWait = time.Minute
		errs := make([]error, parkers)
		var wg sync.WaitGroup
		wg.Go(func() { retiring.Retire(time.Now().Add(-time.Hour)) })
		for p := range parkers {
			wg.Go(func() {
				s := Open(dir)
				s.lockWait = time.Duration(round%97+p*13+1) * time.Microsecond
				errs[p] = s.Park("losses", fmt.Appendf(nil, "r%d-p%d\n", round, p))
			})
		}
		var touchErr error
		touched := fmt.Sprintf("r%d.go", round)
		wg.Go(func() {
			s := Open(dir)
			s.lockWait = time.Duration(round%89+1) * time.Microsecond
			touchErr = s.Touch(Session{ID: "s1", Tool: "codex"}, []string{touched}, time.Now())
		})
		wg.Wait()
		if touchErr != nil {
			t.Fatalf("round %d: touch racing a retire: %v; want nil", round, touchErr)
		}
		if ms, err := Open(dir).Manifests(); err != nil || len(ms) != 1 || ms[0].Files[touched].IsZero() {
			t.Fatalf("round %d: manifests after a retire: %+v, %v; want %s", round, ms, err, touched)
		}
		for p, err := range errs {
			if err != nil {
				t.Fatalf("round %d: park %d racing a retire: %v; want nil", round, p, err)
			}
		}
		var got []string
		err := Open(dir).Take("losses", func(path, _ string) error {
			data, err := os.ReadFile(path)
			got = append(got, strings.Fields(string(data))...)
			return err
		})
		if err != nil {
			t.Fatalf("round %d: take: %v", round, err)
		}
		want := make([]string, parkers)
		for p := range parkers {
			want[p] = fmt.Sprintf("r%d-p%d", round, p)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("round %d: took %v after a retire; want each of %v once", round, got, want)
		}
	}
}

func TestANestedWriteRetriesWhenRetireRemovesItsParents(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	path := filepath.Join(dir, manifestsDir, "codex", "s1~00aa"+deltaExt)
	var calls []string
	mkdirAll = func(name string, perm fs.FileMode) error {
		if len(calls) > 0 {
			calls = append(calls, "mkdir")
			return os.MkdirAll(name, perm)
		}
		parent := filepath.Dir(name)
		if err := os.MkdirAll(parent, perm); err != nil {
			return err
		}
		for _, d := range []string{parent, dir} {
			if err := os.Remove(d); err != nil {
				return err
			}
		}
		err := os.Mkdir(name, perm)
		calls = append(calls, fmt.Sprintf("mkdir after retire: %v", err))
		return err
	}
	t.Cleanup(func() { mkdirAll = os.MkdirAll })
	if err := writeJSON(path, Manifest{SessionID: "s1", Tool: "codex"}); err != nil {
		t.Fatalf("delta write whose parents a retire removed mid-mkdir: %v (calls %q); want nil", err, calls)
	}
	if len(calls) != 2 || !strings.Contains(calls[0], "no such file") {
		t.Errorf("mkdir calls %q; want one that hit ENOENT and one retry", calls)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the delta is missing after the retry: %v", err)
	}
}
