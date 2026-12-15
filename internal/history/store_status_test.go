package history

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func TestBackfillStatusReaders(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTestStore(t, dir)
	ctx := t.Context()
	check := func(worker, view backfillmeta.Status) {
		t.Helper()
		if got, ok, err := s.ReadBackfillStatus(ctx); err != nil || !ok || got != worker {
			t.Fatalf("worker = %+v, %v, %v, want %+v", got, ok, err, worker)
		}
		if got, ok, err := ReadBackfillStatus(ctx, dir, "acc1", "default"); err != nil || !ok || got != worker {
			t.Fatalf("ledger = %+v, %v, %v, want %+v", got, ok, err, worker)
		}
		if got, ok, err := backfillmeta.ReadStatus(ctx, s.path); err != nil || !ok || got != view {
			t.Fatalf("view = %+v, %v, %v, want %+v", got, ok, err, view)
		}
	}
	st := backfillmeta.Status{
		Generation: 7, State: backfillmeta.StatePaused, StartedAt: storeNow, UpdatedAt: storeNow.Add(time.Nanosecond),
		SessionsDone: 1, SessionsRemaining: 2, SessionsFailed: 3, BytesSent: 4, WireBytesSent: 5,
		CurrentRateBps: 6, LastError: "offline", WorkerPID: 8, DeferredFingerprint: "pending", DeferredPasses: 9,
	}
	if err := s.WriteBackfillStatus(ctx, st); err != nil {
		t.Fatal(err)
	}
	check(st, st)
	if _, err := s.db.Exec("UPDATE backfill_status SET generation = -1, started_at_ns = -2, updated_at_ns = 0"); err != nil {
		t.Fatal(err)
	}
	st.UpdatedAt = time.Time{}
	view := st
	view.Generation, view.StartedAt = 0, time.Time{}
	st.Generation, st.StartedAt = ^uint64(0), time.Unix(0, -2).UTC()
	check(st, view)
}

func TestBackfillStatusBeforeMigration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTestStore(t, dir)
	ctx := t.Context()
	if _, err := s.db.Exec("DROP TABLE backfill_status"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := backfillmeta.ReadStatus(ctx, s.path); err != nil || ok {
		t.Fatalf("view should treat an older ledger as empty: %v, %v", ok, err)
	}
	if _, ok, err := s.ReadBackfillStatus(ctx); err == nil || ok || !strings.Contains(err.Error(), "no such table") {
		t.Fatalf("worker should surface the missing table: %v, %v", ok, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, dir)
	if _, ok, err := s.ReadBackfillStatus(ctx); err != nil || ok {
		t.Fatalf("migrated ledger should be empty: %v, %v", ok, err)
	}
	s.FenceAndClose()
	if _, _, err := s.ReadBackfillStatus(ctx); !errors.Is(err, ErrYielded) {
		t.Fatalf("fenced ledger: %v", err)
	}
}

func TestHistoryPathValidation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, tc := range []struct{ account, profile, detail string }{
		{"../a", "default", `account "../a"`},
		{"acc1", ".hidden", `profile ".hidden"`},
		{"acc1", `a\b`, `profile "a\\b"`},
		{"", "default", `account ""`},
	} {
		_, dbErr := DBPath(dir, tc.account, tc.profile)
		_, jobErr := backfillmeta.DBPath(dir, tc.account, tc.profile)
		_, lockErr := LockUpload(dir, tc.account, tc.profile)
		for prefix, err := range map[string]error{"invalid history state ": dbErr, "invalid history ": jobErr, "invalid history lock ": lockErr} {
			if err == nil || err.Error() != prefix+tc.detail {
				t.Errorf("got %v, want %s", err, prefix+tc.detail)
			}
		}
	}
	if _, err := StatePath(dir, "acc1", "default", "../a"); err == nil || err.Error() != `invalid history state enrollment "../a"` {
		t.Fatalf("invalid enrollment: %v", err)
	}
}
