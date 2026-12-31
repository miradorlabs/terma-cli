package daemon

import (
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
)

func TestBackfillDrainAllowsCredentialRotation(t *testing.T) {
	if backfillDrain < api.RefreshBudget+2*secret.WriteTimeout || backfillDrain >= service.StopWindow {
		t.Fatalf("worker drain %v must cover a renewal and its keychain writes within the relay stop window", backfillDrain)
	}
}

func TestDurableBackfillDeadline(t *testing.T) {
	for _, state := range []string{backfillmeta.StateThrottled, backfillmeta.StateOffline, backfillmeta.StateDeferredRetry} {
		t.Run(state, func(t *testing.T) {
			dir := readyDir(t)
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
					if _, _, err := backfillmeta.SetDesired(dir, bfAccount, bfProfile, desired, nil); err != nil {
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

func TestScheduledRetryKeepsRelayAliveAndReplacesCrashBackoff(t *testing.T) {
	dir := readyDir(t)
	j := queueJob(t, dir)
	now := time.Now()
	cfg := BackfillConfig{StateDir: dir, Now: func() time.Time { return now }}
	b := NewBackfill(cfg)
	b.dispatch(j, BackfillExitIncomplete, time.Second)
	now = now.Add(10 * time.Second)
	for _, state := range []string{backfillmeta.StateThrottled, backfillmeta.StateOffline, backfillmeta.StateDeferredRetry} {
		until := now.Add(2 * time.Second)
		if err := backfillmeta.SetWait(dir, j, state, until); err != nil {
			t.Fatal(err)
		}
		b.dispatch(j, BackfillExitDeferred, time.Second)
		if h := holdOf(b); h != nil {
			t.Fatalf("scheduled retry created an extra hold: %+v", h)
		}
		for _, scheduler := range []*Backfill{b, NewBackfill(cfg)} {
			if _, ok := scheduler.next(); ok || !scheduler.Busy() || scheduler.pollDelay() != 2*time.Second {
				t.Fatalf("scheduled worker: ready=%t busy=%t delay=%v", ok, scheduler.Busy(), scheduler.pollDelay())
			}
			st := scheduler.Stats()
			if st == nil || st.State != state || !st.NextAttemptAt.Equal(until) || st.LastError != "" || st.WorkerPID != 0 {
				t.Fatalf("scheduled status=%+v", st)
			}
		}
		now = until
		if got, ok := b.next(); !ok || got.Generation != j.Generation || got.WaitState != "" || !got.NextAttemptAt.IsZero() {
			t.Fatalf("missed scheduled retry at %v: %+v", now, got)
		}
	}
	if _, err := backfillmeta.MarkIdleIf(dir, j.Account, j.Profile, j.Generation); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.next(); ok || b.Busy() {
		t.Error("idle job kept the relay alive")
	}
}

func TestRelayReportsQueuedWithoutAWorker(t *testing.T) {
	dir := readyDir(t)
	queueJob(t, dir)
	b := NewBackfill(BackfillConfig{StateDir: dir})
	if st := b.Stats(); st == nil || st.Running || st.State != backfillmeta.StateQueued {
		t.Fatalf("queued job=%+v", st)
	}
}

func TestRelayStaysAwakeForAnIncompleteJobOnlyUntilItIsPaused(t *testing.T) {
	dir := readyDir(t)
	j := queueJob(t, dir)
	now := time.Now()
	b := NewBackfill(BackfillConfig{StateDir: dir, Poll: time.Minute, Now: func() time.Time { return now }})
	b.dispatch(j, BackfillExitIncomplete, time.Second)
	if _, ok := b.next(); ok || !b.Busy() || b.pollDelay() != backfillBackoff[0] {
		t.Fatalf("incomplete job lost its retry: ready=%t busy=%t delay=%v", ok, b.Busy(), b.pollDelay())
	}
	if _, _, err := backfillmeta.SetDesired(dir, j.Account, j.Profile, backfillmeta.DesiredPaused, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.next(); ok || b.Busy() {
		t.Error("paused job kept the relay awake")
	}
}

func TestRunningWorkerReportsCurrentThrottleAndRespectsReplacements(t *testing.T) {
	dir := readyDir(t)
	job := queueJob(t, dir)
	now := time.Now()
	b := NewBackfill(BackfillConfig{StateDir: dir, Now: func() time.Time { return now }})
	b.running, b.pid = &job, 42
	until := now.Add(3 * time.Second)
	if err := backfillmeta.SetWait(dir, job, backfillmeta.StateThrottled, until); err != nil {
		t.Fatal(err)
	}
	st := b.Stats()
	if st == nil || st.State != backfillmeta.StateThrottled || !st.NextAttemptAt.Equal(until) || st.WorkerPID != 42 || !st.Running {
		t.Fatalf("worker wait missing: %+v", st)
	}
	now = until
	if st := b.Stats(); st.State != backfillmeta.StateRunning || !st.NextAttemptAt.IsZero() {
		t.Errorf("stale wait: %+v", st)
	}
	next := queueJob(t, dir)
	now = now.Add(2 * time.Second)
	if st := b.Stats(); st == nil || st.WorkerPID != 0 || st.Running || st.Generation != next.Generation || st.State != backfillmeta.StateQueued {
		t.Errorf("old worker attached to replacement: %+v", st)
	}
}

func TestNetworkWaitUsesYieldCompatibleWithOlderRelays(t *testing.T) {
	dir := readyDir(t)
	j := queueJob(t, dir)
	now := time.Now()
	until := now.Add(6 * time.Second)
	if err := backfillmeta.SetWait(dir, j, backfillmeta.StateThrottled, until); err != nil {
		t.Fatal(err)
	}
	b := NewBackfill(BackfillConfig{StateDir: dir, Now: func() time.Time { return now }, Poll: time.Minute})
	b.dispatch(j, BackfillExitYielded, time.Second)
	if _, ok := b.next(); ok || !b.Busy() || b.pollDelay() != 6*time.Second {
		t.Fatalf("yield lost the deadline: busy=%t delay=%v", b.Busy(), b.pollDelay())
	}
	now = until
	if _, ok := b.next(); !ok {
		t.Error("missed retry deadline")
	}
}

func TestBackfillSharesWorkerHoldsUntilRecheck(t *testing.T) {
	for _, tc := range []struct {
		exit  int
		state string
		delay time.Duration
	}{
		{BackfillExitNotSetUp, backfillmeta.StatePausedAuth, backfillAuthRecheck},
		{BackfillExitIncomplete, backfillmeta.StateRetryBackoff, backfillBackoff[0]},
	} {
		t.Run(tc.state, func(t *testing.T) {
			dir := readyDir(t)
			job := queueJob(t, dir)
			now := time.Now()
			cfg := BackfillConfig{StateDir: dir, Now: func() time.Time { return now }}
			NewBackfill(cfg).dispatch(job, tc.exit, time.Second)
			got, ok, err := backfillmeta.LoadJob(dir, job.Account, job.Profile)
			if err != nil || !ok || got.WaitState != tc.state || !got.NextAttemptAt.Equal(now.Add(tc.delay)) {
				t.Fatalf("missing sibling deadline: %+v %v", got, err)
			}
			b := NewBackfill(cfg)
			if _, ok := b.next(); ok {
				t.Error("restarted relay bypassed hold")
			}
			now = now.Add(tc.delay)
			if j, ok := b.next(); !ok || j.WaitState != "" || !j.NextAttemptAt.IsZero() {
				t.Errorf("hold survived recheck: %+v", j)
			}
		})
	}
}

func TestExpiredThrottleDoesNotBypassForegroundYield(t *testing.T) {
	dir := readyDir(t)
	job := queueJob(t, dir)
	now := time.Now()
	if err := backfillmeta.SetWait(dir, job, backfillmeta.StateThrottled, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	b := NewBackfill(BackfillConfig{StateDir: dir, Now: func() time.Time { return now }})
	b.dispatch(job, BackfillExitYielded, time.Second)
	if _, ok := b.next(); ok {
		t.Fatal("expired throttle bypassed foreground yield")
	}
	now = now.Add(backfillYieldGap)
	if _, ok := b.next(); !ok {
		t.Fatal("job still held after yield gap")
	}
}
