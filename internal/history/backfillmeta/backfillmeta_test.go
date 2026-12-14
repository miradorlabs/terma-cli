package backfillmeta

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	acct = "acc1"
	prof = "default"
)

func fastWaits() Waits { return Waits{Intent: 200 * time.Millisecond, Lock: 2 * time.Second} }

func TestUpdateJobAdvancesGenerationAndKeepsIdentity(t *testing.T) {
	dir := t.TempDir()
	j, err := UpdateJob(dir, acct, prof, func(j *Job, found bool) error {
		if found {
			t.Fatal("a fresh state dir already had a job")
		}
		j.DesiredState = DesiredRunning
		j.Account = "someone-else"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if j.Generation != 1 || j.Account != acct || j.Profile != prof {
		t.Fatalf("job = %+v, want generation 1 for %s/%s", j, acct, prof)
	}
	paused, found, err := SetDesired(dir, acct, prof, DesiredPaused)
	if err != nil || !found || paused.Generation != 2 || paused.DesiredState != DesiredPaused {
		t.Fatalf("pause = %+v %v %v, want generation 2 paused", paused, found, err)
	}
	fi, err := os.Stat(filepath.Join(dir, "history", "@"+acct, prof, JobFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("backfill.json mode = %v, want 0600", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, "history", "@"+acct, prof, DBFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("queueing created history.db: %v", err)
	}
}

func TestSetDesiredWithoutAJobChangesNothing(t *testing.T) {
	dir := t.TempDir()
	_, found, err := SetDesired(dir, acct, prof, DesiredPaused)
	if err != nil || found {
		t.Fatalf("SetDesired = %v %v, want not found", found, err)
	}
	if JobExists(dir, acct, prof) {
		t.Fatal("pausing with no job created one")
	}
}

func TestMarkIdleIfOnlyForTheSameGeneration(t *testing.T) {
	dir := t.TempDir()
	j, err := UpdateJob(dir, acct, prof, func(j *Job, _ bool) error { j.DesiredState = DesiredRunning; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateJob(dir, acct, prof, func(j *Job, _ bool) error { j.DesiredState = DesiredRunning; return nil }); err != nil {
		t.Fatal(err)
	}
	marked, err := MarkIdleIf(dir, acct, prof, j.Generation)
	if err != nil || marked {
		t.Fatalf("stale MarkIdleIf = %v %v, want no change", marked, err)
	}
	cur, _, _ := LoadJob(dir, acct, prof)
	if cur.DesiredState != DesiredRunning {
		t.Fatalf("a stale worker idled a newer request: %+v", cur)
	}
	marked, err = MarkIdleIf(dir, acct, prof, cur.Generation)
	if err != nil || !marked {
		t.Fatalf("MarkIdleIf = %v %v, want marked", marked, err)
	}
	after, _, _ := LoadJob(dir, acct, prof)
	if after.DesiredState != DesiredIdle || after.Generation != cur.Generation {
		t.Fatalf("after idle = %+v", after)
	}
}

func TestDiscoverWantedJobsListsRunningJobsOldestFirst(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"b", "a", "c"} {
		state := DesiredRunning
		if p == "c" {
			state = DesiredPaused
		}
		if _, err := UpdateJob(dir, acct, p, func(j *Job, _ bool) error { j.DesiredState = state; return nil }); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	jobs, err := DiscoverWantedJobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].Profile != "b" || jobs[1].Profile != "a" {
		t.Fatalf("jobs = %+v, want b then a", jobs)
	}
}

func TestLoadJobFailsClosedOnAnotherAccountsFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := UpdateJob(dir, acct, prof, func(j *Job, _ bool) error { return nil }); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "history", "@"+acct, prof, JobFile)
	dst := filepath.Join(dir, "history", "@acc2", prof, JobFile)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(src)
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadJob(dir, "acc2", prof); err == nil {
		t.Fatal("a job written for another account loaded")
	}
}

func TestForegroundTakesAFreeLock(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireForeground(context.Background(), dir, acct, prof, fastWaits())
	if err != nil {
		t.Fatal(err)
	}
	if !IntentBusy(dir, acct, prof) || !LockBusy(dir, acct, prof) {
		t.Fatal("foreground holds neither lock")
	}
	release()
	if IntentBusy(dir, acct, prof) || LockBusy(dir, acct, prof) {
		t.Fatal("release left a lock held")
	}
	for _, name := range []string{IntentFile, LockFile} {
		if _, err := os.Stat(filepath.Join(dir, "history", "@"+acct, prof, name)); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
	}
}

func TestSecondForegroundExitsBusy(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireForeground(context.Background(), dir, acct, prof, fastWaits())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	start := time.Now()
	if _, err := AcquireForeground(context.Background(), dir, acct, prof, fastWaits()); !errors.Is(err, ErrBusy) {
		t.Fatalf("second foreground = %v, want ErrBusy", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("second foreground took %s to give up", d)
	}
}

func TestForegroundWithoutAJobDoesNotWaitOnABusyLock(t *testing.T) {
	dir := t.TempDir()
	bg, err := AcquireBackground(dir, acct, prof)
	if err != nil {
		t.Fatal(err)
	}
	defer bg()
	start := time.Now()
	if _, err := AcquireForeground(context.Background(), dir, acct, prof, fastWaits()); !errors.Is(err, ErrBusy) {
		t.Fatalf("foreground = %v, want ErrBusy", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("foreground waited %s with no background job queued", d)
	}
}

func TestForegroundPreemptsABackgroundThatYields(t *testing.T) {
	dir := t.TempDir()
	if _, err := UpdateJob(dir, acct, prof, func(j *Job, _ bool) error { j.DesiredState = DesiredIdle; return nil }); err != nil {
		t.Fatal(err)
	}
	bg, err := AcquireBackground(dir, acct, prof)
	if err != nil {
		t.Fatal(err)
	}
	yielded := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		for !IntentBusy(dir, acct, prof) {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		bg()
		yielded <- time.Since(start)
	}()
	release, err := AcquireForeground(context.Background(), dir, acct, prof, fastWaits())
	if err != nil {
		t.Fatalf("foreground = %v, want it to take over from the yielding background", err)
	}
	release()
	if d := <-yielded; d > time.Second {
		t.Errorf("background took %s to see the intent", d)
	}
}

func TestBackgroundYieldsToIntentAndNeverPreempts(t *testing.T) {
	dir := t.TempDir()
	fg, err := AcquireForeground(context.Background(), dir, acct, prof, fastWaits())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireBackground(dir, acct, prof); !errors.Is(err, ErrYield) {
		t.Fatalf("background under a foreground intent = %v, want ErrYield", err)
	}
	fg()
	first, err := AcquireBackground(dir, acct, prof)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	if _, err := AcquireBackground(dir, acct, prof); !errors.Is(err, ErrBusy) {
		t.Fatalf("second background = %v, want ErrBusy", err)
	}
}

func TestReadStatusWithoutADatabase(t *testing.T) {
	dir := t.TempDir()
	path, err := DBPath(dir, acct, prof)
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadStatus(context.Background(), path); err != nil || found {
		t.Fatalf("ReadStatus = %v %v, want not found", found, err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("reading status created %s", filepath.Dir(path))
	}
}

func TestReadStatusReadsTheRowWithoutSidecars(t *testing.T) {
	dir := t.TempDir()
	path, _ := DBPath(dir, acct, prof)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE backfill_status (id INTEGER PRIMARY KEY CHECK (id = 1), generation INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL DEFAULT 'idle',
started_at_ns INTEGER NOT NULL DEFAULT 0, updated_at_ns INTEGER NOT NULL DEFAULT 0, sessions_done INTEGER NOT NULL DEFAULT 0,
sessions_remaining INTEGER NOT NULL DEFAULT 0, sessions_failed INTEGER NOT NULL DEFAULT 0, bytes_sent INTEGER NOT NULL DEFAULT 0,
wire_bytes_sent INTEGER NOT NULL DEFAULT 0, current_rate_bps INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
worker_pid INTEGER NOT NULL DEFAULT 0, deferred_fingerprint TEXT NOT NULL DEFAULT '', deferred_passes INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO backfill_status (id, generation, state, updated_at_ns, sessions_done, bytes_sent, deferred_passes) VALUES (1, 4, 'running', 1700000000000000000, 12, 3456, 2)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st, found, err := ReadStatus(context.Background(), path)
	if err != nil || !found {
		t.Fatalf("ReadStatus = %v %v", found, err)
	}
	if st.Generation != 4 || st.State != "running" || st.SessionsDone != 12 || st.BytesSent != 3456 || st.DeferredPasses != 2 || st.UpdatedAt.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("reading status left %s: %v", suffix, err)
		}
	}
}

func TestLegacyRelayCanObserveDeadlineWithoutRewritingNewJobFields(t *testing.T) {
	dir := t.TempDir()
	j, err := UpdateJob(dir, acct, prof, func(j *Job, _ bool) error {
		j.DesiredState, j.DiscoveryHome = DesiredRunning, dir
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(6 * time.Second).UTC()
	if err := SetWait(dir, j, StateThrottled, until); err != nil {
		t.Fatal(err)
	}
	root, _ := Root(dir, acct, prof)
	path := filepath.Join(root, JobFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var legacy struct {
		WaitState     string    `json:"wait_state"`
		NextAttemptAt time.Time `json:"next_attempt_at"`
	}
	if err := json.Unmarshal(b, &legacy); err != nil || !legacy.NextAttemptAt.Equal(until) || legacy.WaitState != "" {
		t.Fatalf("legacy relay would miss the deadline or erase the home when clearing it: %+v err=%v", legacy, err)
	}
	j.WaitState, j.NextAttemptAt = StateOffline, until
	b, err = json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	got, found, err := LoadJob(dir, acct, prof)
	if err != nil || !found || got.WaitState != StateOffline || !got.NextAttemptAt.Equal(until) {
		t.Errorf("lost old wait: %+v err=%v", got, err)
	}
}

func TestReviewIntentProbesDoNotSignalTakeover(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireBackground(dir, acct, prof)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			for range 100 {
				if IntentBusy(dir, acct, prof) {
					t.Error("another background probe was mistaken for a foreground request")
					return
				}
			}
		})
	}
	close(start)
	wg.Wait()
}
