package daemon

import (
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func TestDurableBackfillDeadline(t *testing.T) {
	for _, state := range []string{backfillmeta.StateThrottled, backfillmeta.StateOffline, backfillmeta.StateDeferredRetry} {
		t.Run(state, func(t *testing.T) {
			dir := t.TempDir()
			job := queueJob(t, dir)
			now := time.Now()
			until := now.Add(time.Hour)
			if err := backfillmeta.SetWait(dir, job, state, until); err != nil {
				t.Fatal(err)
			}
			cfg := BackfillConfig{StateDir: dir, Now: func() time.Time { return now }}
			if _, ok := NewBackfill(cfg).next(); ok {
				t.Fatal("restart bypassed hold")
			}
			sibling, err := backfillmeta.UpdateJob(dir, bfAccount, "other", func(j *backfillmeta.Job, _ bool) error { j.DesiredState = backfillmeta.DesiredRunning; return nil })
			if err != nil {
				t.Fatal(err)
			}
			if j, ok := NewBackfill(cfg).next(); !ok || j.Profile != sibling.Profile {
				t.Fatal("healthy sibling did not run")
			}
			if _, err := backfillmeta.MarkIdleIf(dir, bfAccount, sibling.Profile, sibling.Generation); err != nil {
				t.Fatal(err)
			}
			if backfillmeta.Waiting(state) {
				for _, desired := range []string{backfillmeta.DesiredPaused, backfillmeta.DesiredRunning} {
					if _, _, err := backfillmeta.SetDesired(dir, bfAccount, bfProfile, desired); err != nil {
						t.Fatal(err)
					}
				}
				if err := backfillmeta.SetWait(dir, job, "", time.Time{}); err != nil {
					t.Fatal(err)
				}
			}
			now = until.Add(-time.Nanosecond)
			if _, ok := NewBackfill(cfg).next(); ok {
				t.Fatal("deadline shortened")
			}
			now = until
			if j, ok := NewBackfill(cfg).next(); !ok || j.Profile != bfProfile {
				t.Fatal("job did not resume at deadline")
			}
		})
	}
}
