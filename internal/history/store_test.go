package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

var storeNow = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

func sampleLegacyState(enrollment string) RouteState {
	st := NewRouteState("acc1", "default", enrollment, "p-"+enrollment)
	st.MarkDone("claude", "done-1", storeNow, 4, 40)
	st.SetStreamOffsets("claude", "done-1", map[string]int64{"": 99})
	st.MarkInProgress("claude", "ip-1", storeNow, 2, 20, storeNow.Add(-time.Hour))
	st.MarkFailed("claude", "bad-1", storeNow, "rejected", 3)
	return st
}

func profileDir(stateDir string) string {
	return filepath.Join(stateDir, Dir, "@acc1", "default")
}

func writeLegacy(t *testing.T, stateDir string, st RouteState) string {
	t.Helper()
	path, err := StatePath(stateDir, st.Account, st.Profile, st.Enrollment)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func openTestStore(t *testing.T, stateDir string) *Store {
	t.Helper()
	s, err := OpenStoreForUpload(stateDir, "acc1", "default")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func assertNoSidecars(t *testing.T, stateDir string) {
	t.Helper()
	for _, suffix := range []string{"-wal", "-shm", "-journal", ".tmp"} {
		if _, err := os.Lstat(filepath.Join(profileDir(stateDir), historyDBName+suffix)); err == nil {
			t.Fatalf("%s%s left behind", historyDBName, suffix)
		}
	}
}

func TestLedgerMigratesLegacyStateAtomically(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	want := map[string]RouteState{"enr-a": sampleLegacyState("enr-a"), "enr-b": sampleLegacyState("enr-b")}
	var paths []string
	for _, st := range want {
		paths = append(paths, writeLegacy(t, stateDir, st))
	}
	s := openTestStore(t, stateDir)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	assertNoSidecars(t, stateDir)
	for _, p := range paths {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s still present after migration", p)
		}
		if _, err := os.Lstat(p + migratedSuffix); err != nil {
			t.Fatalf("%s was not retired: %v", p+migratedSuffix, err)
		}
	}
	for eid, st := range want {
		got, found, err := LoadState(stateDir, "acc1", "default", eid, st.ProjectID)
		if err != nil || !found {
			t.Fatalf("load %s: found=%v err=%v", eid, found, err)
		}
		if len(got.Done) != 1 || len(got.InProgress) != 1 || len(got.Failed) != 1 {
			t.Fatalf("%s migrated to %+v", eid, got)
		}
		if got.Done[SessionKey("claude", "done-1")].StreamOffsets[""] != 99 {
			t.Fatalf("%s lost stream offsets: %+v", eid, got.Done)
		}
		if f := got.Failed[SessionKey("claude", "bad-1")]; f.Reason != "rejected" || f.RejectedRecords != 3 || !f.FailedAt.Equal(storeNow) {
			t.Fatalf("%s failed record = %+v", eid, f)
		}
		if ip := got.InProgress[SessionKey("claude", "ip-1")]; !ip.SourceModTime.Equal(storeNow.Add(-time.Hour)) {
			t.Fatalf("%s in-progress record = %+v", eid, ip)
		}
	}
	if _, found, err := LoadState(stateDir, "acc1", "default", "enr-new", "p-new"); err != nil || found {
		t.Fatalf("new enrollment found=%v err=%v, want empty state from the ledger", found, err)
	}
}

func TestLedgerFailsClosedOnBadLegacyState(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]func(t *testing.T, stateDir string){
		"corrupt": func(t *testing.T, stateDir string) {
			path := writeLegacy(t, stateDir, sampleLegacyState("enr-a"))
			if err := os.WriteFile(path, []byte("{nope"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"foreign account": func(t *testing.T, stateDir string) {
			st := sampleLegacyState("enr-a")
			path := writeLegacy(t, stateDir, st)
			st.Account = "acc2"
			b, _ := json.Marshal(st)
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			write(t, stateDir)
			if s, err := OpenStoreForUpload(stateDir, "acc1", "default"); err == nil {
				_ = s.Close()
				t.Fatal("opened a ledger over a bad legacy state file")
			}
			if _, err := os.Lstat(filepath.Join(profileDir(stateDir), historyDBName)); err == nil {
				t.Fatal("history.db published despite a bad legacy file")
			}
			assertNoSidecars(t, stateDir)
		})
	}
}

func TestLedgerImportsStrayJSONWithoutOverwriting(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	s := openTestStore(t, stateDir)
	newer := NewRouteState("acc1", "default", "enr-a", "p-a")
	newer.MarkDone("claude", "ip-1", storeNow.Add(time.Hour), 9, 90)
	if err := s.ReplaceRouteState(newer); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	stray := writeLegacy(t, stateDir, sampleLegacyState("enr-a"))
	if got, _, err := LoadState(stateDir, "acc1", "default", "enr-a", "p-a"); err != nil || len(got.Failed) != 0 {
		t.Fatalf("ledger is not the sole authority once it exists: %+v err=%v", got, err)
	}
	s = openTestStore(t, stateDir)
	got, _, err := s.LoadRouteState("enr-a", "p-a")
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsDone(SessionKey("claude", "ip-1")) || got.IsInProgress(SessionKey("claude", "ip-1")) {
		t.Fatalf("stray import overwrote a newer ledger row: %+v", got)
	}
	if !got.IsDone(SessionKey("claude", "done-1")) {
		t.Fatalf("stray import dropped a legacy row: %+v", got)
	}
	if _, err := os.Lstat(stray + migratedSuffix); err != nil {
		t.Fatalf("stray file not retired: %v", err)
	}
}

func TestDoneBoundaryReadsTheLedgerWithoutLeavingSidecars(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	s := openTestStore(t, stateDir)
	st := NewRouteState("acc1", "default", "enr-a", "p-a")
	st.MarkDone("muse", "s1", storeNow, 1, 1)
	st.SetStreamOffsets("muse", "s1", map[string]int64{"": 40})
	st.MarkDone("muse", "plain", storeNow, 1, 1)
	if err := s.ReplaceRouteState(st); err != nil {
		t.Fatal(err)
	}
	if got, ok := DoneBoundary(stateDir, "acc1", "default", "enr-a", "muse", "s1"); !ok || got[""] != 40 {
		t.Fatalf("live ledger boundary = %v %v", got, ok)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got, ok := DoneBoundary(stateDir, "acc1", "default", "enr-a", "muse", "s1"); !ok || got[""] != 40 {
		t.Fatalf("closed ledger boundary = %v %v", got, ok)
	}
	if _, ok := DoneBoundary(stateDir, "acc1", "default", "enr-a", "muse", "plain"); ok {
		t.Fatal("a done session without offsets reported a boundary")
	}
	if _, ok := DoneBoundary(stateDir, "acc2", "default", "enr-a", "muse", "s1"); ok {
		t.Fatal("another account read this ledger")
	}
	assertNoSidecars(t, stateDir)
}

func TestLedgerReadsStaySafeBesideAWriter(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	s := openTestStore(t, stateDir)
	rec := SessionRecord{SourceSystem: "claude", SessionID: "s1", UpdatedAt: storeNow, StreamOffsets: map[string]int64{"": 1}}
	if err := s.PutDone("enr-a", "p-a", rec); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	defer func() {
		close(stop)
		wg.Wait()
	}()
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			rec.StreamOffsets[""]++
			if err := s.PutDone("enr-a", "p-a", rec); err != nil {
				t.Error(err)
				return
			}
		}
	})
	last := int64(1)
	for range 200 {
		st, _, err := LoadState(stateDir, "acc1", "default", "enr-a", "p-a")
		if err != nil {
			t.Fatal(err)
		}
		snapshot := st.Done[SessionKey("claude", "s1")].StreamOffsets[""]
		boundary, ok := DoneBoundary(stateDir, "acc1", "default", "enr-a", "claude", "s1")
		if !ok || snapshot < last || boundary[""] < snapshot {
			t.Fatalf("offset went backwards or disappeared: previous %d, snapshot %d, boundary %v", last, snapshot, boundary)
		}
		last = boundary[""]
	}
	if last == 1 {
		t.Fatal("no concurrent write was observed")
	}
}

func TestFencedStoreRejectsEveryLaterWrite(t *testing.T) {
	t.Parallel()
	s := openTestStore(t, t.TempDir())
	s.FenceAndClose()
	if err := s.PutInProgress("enr-a", "p-a", SessionRecord{SourceSystem: "claude", SessionID: "x"}, true); !errors.Is(err, ErrYielded) {
		t.Fatalf("write after fence err = %v, want ErrYielded", err)
	}
	if err := s.WriteBackfillStatus(context.Background(), backfillmeta.Status{Generation: 1}); !errors.Is(err, ErrYielded) {
		t.Fatalf("status write after fence err = %v, want ErrYielded", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStoreUsesDurablePragmas(t *testing.T) {
	t.Parallel()
	s := openTestStore(t, t.TempDir())
	pragma := func(name string) string {
		var v string
		if err := s.db.QueryRowContext(context.Background(), "PRAGMA "+name).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if err := s.PutInProgress("enr-a", "p-a", SessionRecord{SourceSystem: "claude", SessionID: "x"}, true); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"journal_mode": "wal", "synchronous": "1", "fullfsync": "1", "busy_timeout": "5000", "foreign_keys": "1"} {
		if got := pragma(name); got != want {
			t.Errorf("PRAGMA %s = %s, want %s", name, got, want)
		}
	}
	if mode := fileMode(t, s.Path()); mode != 0o600 {
		t.Errorf("history.db mode = %o, want 600", mode)
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestBackfillStatusNeverMovesBackAGeneration(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	s := openTestStore(t, stateDir)
	ctx := context.Background()
	if err := s.WriteBackfillStatus(ctx, backfillmeta.Status{Generation: 5, State: backfillmeta.StateRunning, SessionsDone: 3}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteBackfillStatus(ctx, backfillmeta.Status{Generation: 4, State: backfillmeta.StateComplete}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.ReadBackfillStatus(ctx)
	if err != nil || !ok || got.Generation != 5 || got.State != backfillmeta.StateRunning || got.SessionsDone != 3 {
		t.Fatalf("status = %+v ok=%v err=%v, want generation 5 kept", got, ok, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	got, ok, err = ReadBackfillStatus(ctx, stateDir, "acc1", "default")
	if err != nil || !ok || got.Generation != 5 {
		t.Fatalf("offline status = %+v ok=%v err=%v", got, ok, err)
	}
	assertNoSidecars(t, stateDir)
}

func TestLockUploadLeavesItsLockFileInPlace(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	unlock, err := LockUpload(stateDir, "acc1", "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockUpload(stateDir, "acc1", "default"); !errors.Is(err, ErrUploadRunning) {
		t.Fatalf("second lock err = %v, want ErrUploadRunning", err)
	}
	unlock()
	if _, err := os.Lstat(filepath.Join(profileDir(stateDir), "upload.lock")); err != nil {
		t.Fatalf("upload.lock removed on unlock: %v", err)
	}
	again, err := LockUpload(stateDir, "acc1", "default")
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func BenchmarkDoneBoundary(b *testing.B) {
	stateDir := b.TempDir()
	s, err := OpenStoreForUpload(stateDir, "acc1", "default")
	if err != nil {
		b.Fatal(err)
	}
	if err := s.write(false, func(ctx context.Context, tx *sql.Tx) error {
		for i := range 30000 {
			rec := SessionRecord{SourceSystem: "claude", SessionID: fmt.Sprintf("s-%05d", i), UpdatedAt: storeNow, StreamOffsets: map[string]int64{"": int64(i)}}
			if err := putSessionRecord(ctx, tx, "INSERT OR REPLACE", "enr-a", "p-a", sessionStateDone, rec); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	if err := s.Close(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		if _, ok := DoneBoundary(stateDir, "acc1", "default", "enr-a", "claude", fmt.Sprintf("s-%05d", 1+i%29999)); !ok {
			b.Fatal("missing boundary")
		}
	}
}

func BenchmarkStoreCommits(b *testing.B) {
	for _, tc := range []struct {
		name string
		run  func(s *Store, i int) error
	}{
		{"durable_done", func(s *Store, i int) error {
			return s.PutDone("enr-a", "p-a", SessionRecord{SourceSystem: "claude", SessionID: fmt.Sprintf("d-%d", i), UpdatedAt: storeNow})
		}},
		{"checkpoint", func(s *Store, i int) error {
			return s.UpdateCheckpoint("enr-a", SessionKey("claude", "ip"), i+1, "hash")
		}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s, err := OpenStoreForUpload(b.TempDir(), "acc1", "default")
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if err := s.PutInProgress("enr-a", "p-a", SessionRecord{SourceSystem: "claude", SessionID: "ip", UpdatedAt: storeNow}, true); err != nil {
				b.Fatal(err)
			}
			var lat []time.Duration
			for i := 0; b.Loop(); i++ {
				start := time.Now()
				if err := tc.run(s, i); err != nil {
					b.Fatal(err)
				}
				lat = append(lat, time.Since(start))
			}
			slices.Sort(lat)
			b.ReportMetric(float64(lat[len(lat)/2].Microseconds()), "p50-us")
			b.ReportMetric(float64(lat[len(lat)*99/100].Microseconds()), "p99-us")
		})
	}
}
