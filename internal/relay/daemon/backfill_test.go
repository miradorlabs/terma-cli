package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

const (
	bfAccount = "acc1"
	bfProfile = "default"
)

func childScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake upload worker is a shell script")
	}
	path := filepath.Join(t.TempDir(), "terma")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func queueJob(t *testing.T, stateDir string) backfillmeta.Job {
	t.Helper()
	j, err := backfillmeta.UpdateJob(stateDir, bfAccount, bfProfile, func(j *backfillmeta.Job, _ bool) error {
		j.DesiredState = backfillmeta.DesiredRunning
		j.ActiveWindow = "1h"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func newTestBackfill(t *testing.T, stateDir, exe string, tweak func(*BackfillConfig)) (*Backfill, func()) {
	t.Helper()
	cfg := BackfillConfig{StateDir: stateDir, Exe: exe, Env: []string{"PATH=" + os.Getenv("PATH"), "GIT_DIR=/nope", "GOMAXPROCS=64"},
		Poll: 20 * time.Millisecond, WatchEvery: 20 * time.Millisecond, Drain: 300 * time.Millisecond, StatsMaxAge: time.Nanosecond}
	if tweak != nil {
		tweak(&cfg)
	}
	b := NewBackfill(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { b.Run(ctx); close(done) }()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the backfill supervisor did not stop")
		}
	}
	t.Cleanup(stop)
	return b, stop
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func holdOf(b *Backfill) *backfillHold {
	b.mu.Lock()
	defer b.mu.Unlock()
	if h := b.holds[bfAccount+"/"+bfProfile]; h != nil {
		c := *h
		return &c
	}
	return nil
}

func TestBackfillSpawnsTheSupervisedWorkerWithItsEnvironment(t *testing.T) {
	stateDir := readyDir(t)
	j := queueJob(t, stateDir)
	var out strings.Builder
	b := NewBackfill(BackfillConfig{
		StateDir: stateDir,
		Exe:      childScript(t, `printf '%s\n' "$@" "GOMAXPROCS=$GOMAXPROCS" "GOMEMLIMIT=$GOMEMLIMIT" "GIT_DIR=${GIT_DIR+set}"`),
		Env:      []string{"GIT_DIR=/nope", "GOMAXPROCS=64"},
		Start: func(cmd *exec.Cmd) error {
			cmd.Stdout = &out
			return cmd.Start()
		},
	})
	b.runChild(t.Context(), j)
	want := strings.Join([]string{
		"history", "upload", "--background", "--supervised", "--profile", "default",
		"--expect-account", "acc1", "--job-gen", strconv.FormatUint(j.Generation, 10),
		"GOMAXPROCS=2", "GOMEMLIMIT=200MiB", "GIT_DIR=",
	}, "\n") + "\n"
	if got := out.String(); got != want {
		t.Errorf("worker saw %q, want %q", got, want)
	}
}

func TestBackfillExitCodesDecideWhatHappensNext(t *testing.T) {
	cases := []struct {
		exit  string
		state string
		min   time.Duration
	}{
		{"3", backfillmeta.StateRetryBackoff, 9 * time.Second},
		{"1", backfillmeta.StateRetryBackoff, 9 * time.Second},
		{"77", backfillmeta.StateDeferredRetry, 59 * time.Minute},
		{"6", backfillmeta.StatePausedAuth, 0},
		{"7", backfillmeta.StatePausedAuth, 0},
		{"76", backfillmeta.StateYielded, 0},
	}
	for _, c := range cases {
		t.Run("exit "+c.exit, func(t *testing.T) {
			stateDir := readyDir(t)
			var runs atomic.Int32
			counter := filepath.Join(t.TempDir(), "runs")
			exe := childScript(t, `echo x >> `+counter+`; exit `+c.exit)
			queueJob(t, stateDir)
			b, stop := newTestBackfill(t, stateDir, exe, nil)
			waitFor(t, "a hold", func() bool { h := holdOf(b); return h != nil && h.state == c.state })
			h := holdOf(b)
			if c.min > 0 && time.Until(h.until) < c.min {
				t.Errorf("retry in %s, want at least %s", time.Until(h.until), c.min)
			}
			st := b.Stats()
			if st == nil || st.State != c.state {
				t.Errorf("stats = %+v, want state %s", st, c.state)
			}
			stop()
			data, _ := os.ReadFile(counter)
			runs.Store(int32(strings.Count(string(data), "x")))
			if c.min > 0 && runs.Load() != 1 {
				t.Errorf("worker ran %d times during its backoff, want 1", runs.Load())
			}
		})
	}
}

func TestBackfillBacksOffLongerEachFailure(t *testing.T) {
	b := NewBackfill(BackfillConfig{StateDir: readyDir(t)})
	j := backfillmeta.Job{Account: bfAccount, Profile: bfProfile, Generation: 1}
	var waits []time.Duration
	for range 5 {
		before := time.Now()
		b.dispatch(j, 3, time.Second)
		waits = append(waits, holdOf(b).until.Sub(before).Round(time.Second))
	}
	want := []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute, 5 * time.Minute}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("backoffs = %v, want %v", waits, want)
		}
	}
	b.dispatch(j, 3, 2*time.Minute)
	if got := time.Until(holdOf(b).until).Round(time.Second); got != 10*time.Second {
		t.Errorf("after a healthy run the backoff is %s, want it reset to 10s", got)
	}
}

func TestBackfillClosesStdinWhenThePauseAdvancesTheGeneration(t *testing.T) {
	stateDir := readyDir(t)
	exe := childScript(t, `cat >/dev/null; exit 76`)
	queueJob(t, stateDir)
	b, _ := newTestBackfill(t, stateDir, exe, nil)
	waitFor(t, "the worker to start", b.Busy)
	if _, _, err := backfillmeta.SetDesired(stateDir, bfAccount, bfProfile, backfillmeta.DesiredPaused, nil); err != nil {
		t.Fatal(err)
	}
	b.Nudge()
	waitFor(t, "the worker to yield", func() bool { return !b.Busy() })
	if st := b.Stats(); st == nil || st.State != backfillmeta.StatePaused {
		t.Errorf("stats = %+v, want paused", st)
	}
}

func TestBackfillStopDrainsThenKillsAStuckWorker(t *testing.T) {
	stateDir := readyDir(t)
	exe := childScript(t, `trap '' TERM INT; cat >/dev/null; sleep 30`)
	queueJob(t, stateDir)
	b, stop := newTestBackfill(t, stateDir, exe, nil)
	waitFor(t, "the worker to start", b.Busy)
	start := time.Now()
	stop()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("stop took %s with a 300ms drain", d)
	}
	if b.Busy() {
		t.Fatal("the supervisor still reports a worker")
	}
}

func TestBackfillNeverSpawnsAJobItsProfileNoLongerMatches(t *testing.T) {
	stateDir := readyDir(t)
	marker := filepath.Join(t.TempDir(), "ran")
	exe := childScript(t, `touch `+marker)
	queueJob(t, stateDir)
	b, _ := newTestBackfill(t, stateDir, exe, func(c *BackfillConfig) {
		c.Check = func(backfillmeta.Job) error { return errors.New("signed in as someone else") }
	})
	waitFor(t, "paused_auth", func() bool { h := holdOf(b); return h != nil && h.state == backfillmeta.StatePausedAuth })
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a job for another account ran")
	}
	if st := b.Stats(); st == nil || st.State != backfillmeta.StatePausedAuth || !strings.Contains(st.LastError, "someone else") {
		t.Errorf("stats = %+v, want paused_auth before any database exists", st)
	}
}

func TestBackfillBacksOffAFailingPreSpawnCheckUntilNudged(t *testing.T) {
	stateDir := readyDir(t)
	marker := filepath.Join(t.TempDir(), "ran")
	exe := childScript(t, `touch `+marker)
	queueJob(t, stateDir)
	var checks atomic.Int32
	var locked atomic.Bool
	locked.Store(true)
	b, _ := newTestBackfill(t, stateDir, exe, func(c *BackfillConfig) {
		c.Check = func(backfillmeta.Job) error {
			checks.Add(1)
			if locked.Load() {
				return errors.New("keychain locked")
			}
			return nil
		}
	})
	waitFor(t, "paused_auth", func() bool { h := holdOf(b); return h != nil && h.state == backfillmeta.StatePausedAuth })
	time.Sleep(200 * time.Millisecond)
	if n := checks.Load(); n != 1 {
		t.Fatalf("pre-spawn check ran %d times within 200ms of 20ms polls, want 1 (held for a minute)", n)
	}
	locked.Store(false)
	b.Nudge()
	waitFor(t, "the nudged worker after the check passes", func() bool { _, err := os.Stat(marker); return err == nil })
}

func TestBackfillWaitsWhileAForegroundUploadHoldsTheProfile(t *testing.T) {
	stateDir := readyDir(t)
	marker := filepath.Join(t.TempDir(), "ran")
	exe := childScript(t, `touch `+marker)
	queueJob(t, stateDir)
	fg, err := backfillmeta.AcquireForeground(context.Background(), stateDir, bfAccount, bfProfile, backfillmeta.DefaultWaits())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := newTestBackfill(t, stateDir, exe, nil)
	waitFor(t, "a yielded hold", func() bool { h := holdOf(b); return h != nil && h.waitLocks })
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the worker ran under a foreground upload")
	}
	fg()
	waitFor(t, "the worker to run after the foreground", func() bool { _, err := os.Stat(marker); return err == nil })
}

func TestBackfillNudgeWakesTheSupervisor(t *testing.T) {
	stateDir := readyDir(t)
	marker := filepath.Join(t.TempDir(), "ran")
	exe := childScript(t, `touch `+marker)
	b, _ := newTestBackfill(t, stateDir, exe, func(c *BackfillConfig) { c.Poll = time.Hour })
	time.Sleep(50 * time.Millisecond)
	if b.Stats() != nil {
		t.Fatal("stats without any job are not empty")
	}
	queueJob(t, stateDir)
	b.Nudge()
	waitFor(t, "the nudged worker", func() bool { _, err := os.Stat(marker); return err == nil })
}

func TestRelayIdleExitWaitsForABusyBackfill(t *testing.T) {
	r := relay.New(relay.Options{})
	served := make(chan error)
	busy := atomic.Bool{}
	busy.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	stateDir := readyDir(t)
	if err := os.MkdirAll(filepath.Dir(claim.TokenPath(stateDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim.TokenPath(stateDir), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	why, _, _ := watch(ctx, r, stateDir, nil, func() {}, time.Nanosecond, busy.Load, served, nil)
	if why != stopAsked {
		t.Fatalf("watch stopped for %v while the backfill was busy, want only when asked", why)
	}
}

func TestBackfillStopsAWorkerWhoseJobFileBecameUnreadable(t *testing.T) {
	t.Parallel()
	stateDir := readyDir(t)
	j := queueJob(t, stateDir)
	b := NewBackfill(BackfillConfig{StateDir: stateDir})
	if b.superseded(j) {
		t.Fatal("a current running job reads as superseded")
	}
	root, err := backfillmeta.Root(stateDir, bfAccount, bfProfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, backfillmeta.JobFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !b.superseded(j) {
		t.Error("an unreadable job file let the worker keep running")
	}
}

func readyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := config.MarkStateReady(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLostSetupLeavesTheJobAlone(t *testing.T) {
	dir := readyDir(t)
	job, err := backfillmeta.UpdateJob(dir, bfAccount, bfProfile, func(j *backfillmeta.Job, _ bool) error {
		j.DesiredState = backfillmeta.DesiredRunning
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b := NewBackfill(BackfillConfig{StateDir: dir, Check: func(backfillmeta.Job) error { return errors.New("not signed in") }})
	b.setScheduled(time.Now().Add(-time.Second))
	if err := os.WriteFile(filepath.Join(dir, config.StateFormatFile), []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.dispatch(job, BackfillExitNotSetUp, time.Second)
	if _, ok := b.next(); ok {
		t.Error("a job started without setup")
	}
	if b.Busy() || b.pollDelay() != b.cfg.Poll {
		t.Errorf("busy %v, next look in %s, want an idle relay", b.Busy(), b.pollDelay())
	}
	if after, _, err := backfillmeta.LoadJob(dir, bfAccount, bfProfile); err != nil || after.UpdatedAtNS != job.UpdatedAtNS || after.WaitState != "" {
		t.Errorf("job rewritten without setup: %+v (%v)", after, err)
	}
}
