package daemon

import (
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func TestWaitForForegroundDoesNotProbeCredentials(t *testing.T) {
	dir := readyDir(t)
	queueJob(t, dir)
	release, err := backfillmeta.AcquireForeground(t.Context(), dir, bfAccount, bfProfile, backfillmeta.DefaultWaits())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	calls := 0
	b := NewBackfill(BackfillConfig{StateDir: dir, Check: func(backfillmeta.Job) error { calls++; return nil }})
	for range 3 {
		if _, ok := b.next(); ok {
			t.Fatal("started under foreground")
		}
	}
	if calls != 0 {
		t.Fatalf("checked credentials %d times", calls)
	}
}

func TestSupersededWorkerThatIgnoresEOFIsReaped(t *testing.T) {
	dir := readyDir(t)
	queueJob(t, dir)
	b, _ := newTestBackfill(t, dir, childScript(t, "cat >/dev/null; sleep 30"), nil)
	waitFor(t, "worker", b.Busy)
	if _, _, err := backfillmeta.SetDesired(dir, bfAccount, bfProfile, backfillmeta.DesiredPaused, nil); err != nil {
		t.Fatal(err)
	}
	b.Nudge()
	start := time.Now()
	waitFor(t, "drain", func() bool { return !b.Busy() || time.Since(start) > 3*time.Second })
	if b.Busy() {
		t.Fatal("worker still running after supersession")
	}
}
