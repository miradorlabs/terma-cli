package daemon

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
)

const (
	BackfillExitComplete      = 0
	BackfillExitIncomplete    = 3
	BackfillExitUploadRunning = 4
	BackfillExitNotSetUp      = 5
	BackfillExitSignedOut     = 6
	BackfillExitAccount       = 7
	BackfillExitYielded       = 76
	BackfillExitDeferred      = 77
)

const (
	backfillPoll        = 5 * time.Second
	backfillWatchEvery  = time.Second
	backfillDrain       = service.StopWindow - 5*time.Second
	backfillHealthyRun  = time.Minute
	backfillDeferredMin = time.Hour
	backfillYieldGap    = time.Second
	backfillAuthRecheck = time.Minute
	backfillChildProcs  = "2"
	backfillChildMemory = "200MiB"
	backfillStatsMaxAge = time.Second
)

var backfillBackoff = []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute}

type BackfillConfig struct {
	RetryEnd    func(context.Context, backfillmeta.Job)
	StateDir    string
	Exe         string
	Env         []string
	Check       func(job backfillmeta.Job) error
	Logf        func(format string, args ...any)
	Poll        time.Duration
	Drain       time.Duration
	Now         func() time.Time
	Start       func(cmd *exec.Cmd) error
	WatchEvery  time.Duration
	StatsMaxAge time.Duration
}

type backfillHold struct {
	state      string
	until      time.Time
	waitLocks  bool
	generation uint64
	attempts   int
	lastErr    string
	onNudge    bool
}

type Backfill struct {
	endCursor int
	cfg       BackfillConfig
	nudge     chan struct{}

	mu        sync.Mutex
	running   *backfillmeta.Job
	scheduled time.Time
	pid       int
	holds     map[string]*backfillHold

	statsMu   sync.Mutex
	statsAt   time.Time
	statsSnap *relay.HistoryBackfillStats
}

func NewBackfill(cfg BackfillConfig) *Backfill {
	if cfg.Poll <= 0 {
		cfg.Poll = backfillPoll
	}
	if cfg.Drain <= 0 {
		cfg.Drain = backfillDrain
	}
	if cfg.WatchEvery <= 0 {
		cfg.WatchEvery = backfillWatchEvery
	}
	if cfg.StatsMaxAge <= 0 {
		cfg.StatsMaxAge = backfillStatsMaxAge
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Start == nil {
		cfg.Start = func(cmd *exec.Cmd) error { return cmd.Start() }
	}
	if cfg.Env == nil {
		cfg.Env = os.Environ()
	}
	return &Backfill{cfg: cfg, nudge: make(chan struct{}, 1), holds: map[string]*backfillHold{}}
}

func jobKey(j backfillmeta.Job) string { return j.Account + "/" + j.Profile }

func (b *Backfill) Nudge() {
	select {
	case b.nudge <- struct{}{}:
	default:
	}
}

func (b *Backfill) Busy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running != nil || !b.scheduled.IsZero()
}

func (b *Backfill) logf(format string, args ...any) {
	if b.cfg.Logf != nil {
		b.cfg.Logf(format, args...)
	}
}

func (b *Backfill) Run(stopCtx context.Context) {
	defer b.setScheduled(time.Time{})
	for {
		if stopCtx.Err() != nil {
			return
		}
		if job, ok := b.next(); ok {
			b.runChild(stopCtx, job)
			continue
		}
		finish := b.idleEnd(stopCtx)
		t := time.NewTimer(b.pollDelay())
		select {
		case <-stopCtx.Done():
			t.Stop()
			finish()
			return
		case <-b.nudge:
			t.Stop()
			b.releaseNudgeHolds()
		case <-t.C:
		}
		finish()
	}
}

func (b *Backfill) setScheduled(at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.scheduled = at
}

func (b *Backfill) pollDelay() time.Duration {
	b.mu.Lock()
	at := b.scheduled
	b.mu.Unlock()
	if at.IsZero() {
		return b.cfg.Poll
	}
	return min(b.cfg.Poll, max(0, at.Sub(b.cfg.Now())))
}

func (b *Backfill) idleEnd(ctx context.Context) func() {
	if b.cfg.RetryEnd == nil {
		return func() {}
	}
	jobs, _ := backfillmeta.DiscoverJobs(b.cfg.StateDir)
	for range jobs {
		j := jobs[b.endCursor%len(jobs)]
		b.endCursor = (b.endCursor + 1) % len(jobs)
		if j.ServerKey || j.DesiredState != backfillmeta.DesiredRunning && j.DesiredState != backfillmeta.DesiredIdle {
			continue
		}
		work, cancel := context.WithTimeout(ctx, 5*time.Second)
		done := make(chan struct{})
		go func() { defer close(done); b.cfg.RetryEnd(work, j) }()
		return func() { cancel(); <-done }
	}
	return func() {}
}

func (b *Backfill) next() (backfillmeta.Job, bool) {
	jobs, err := backfillmeta.DiscoverWantedJobs(b.cfg.StateDir)
	if err != nil {
		b.logf("history backfill: %v", err)
	}
	now := b.cfg.Now()
	var scheduled time.Time
	for _, j := range jobs {
		at := j.NextAttemptAt
		h := b.holdFor(j)
		if j.WaitState == backfillmeta.StatePausedAuth && h.onNudge && h.until.IsZero() {
			at = time.Time{}
		}
		if h.until.After(now) {
			if h.state == backfillmeta.StatePausedAuth || h.waitLocks {
				continue
			}
			if h.until.After(at) {
				at = h.until
			}
		}
		if at.After(now) {
			if scheduled.IsZero() || at.Before(scheduled) {
				scheduled = at
			}
			continue
		}
		if err := j.CheckReady(b.cfg.StateDir, b.cfg.Check); err != nil {
			if errors.Is(err, backfillmeta.ErrBusy) {
				b.hold(j, &backfillHold{state: backfillmeta.StateYielded, waitLocks: true, until: now.Add(b.cfg.Poll)})
				continue
			}
			b.pauseAuth(j, err.Error())
			continue
		}
		if j.WaitState != "" {
			if err := backfillmeta.SetWait(b.cfg.StateDir, j, "", time.Time{}); err != nil {
				b.backoff(j, 0, err.Error())
				continue
			}
			j.WaitState, j.NextAttemptAt = "", time.Time{}
		}
		return j, true
	}
	b.setScheduled(scheduled)
	return backfillmeta.Job{}, false
}

func (b *Backfill) holdFor(j backfillmeta.Job) backfillHold {
	b.mu.Lock()
	defer b.mu.Unlock()
	if h := b.holds[jobKey(j)]; h != nil && h.generation == j.Generation {
		return *h
	}
	return backfillHold{}
}

func (b *Backfill) hold(j backfillmeta.Job, h *backfillHold) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if prev := b.holds[jobKey(j)]; prev != nil && prev.generation == j.Generation {
		h.attempts = max(h.attempts, prev.attempts)
	}
	h.generation = j.Generation
	b.holds[jobKey(j)] = h
}

func (b *Backfill) releaseNudgeHolds() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.holds {
		if h.onNudge {
			h.until = time.Time{}
		}
	}
}

func (b *Backfill) clearHold(j backfillmeta.Job) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.holds, jobKey(j))
}

func (b *Backfill) childArgs(j backfillmeta.Job) []string {
	return []string{"history", "upload", "--background", "--supervised",
		"--profile", j.Profile, "--expect-account", j.Account, "--job-gen", strconv.FormatUint(j.Generation, 10)}
}

func backfillEnv(base []string) []string {
	drop := []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GOMAXPROCS", "GOMEMLIMIT"}
	out := make([]string, 0, len(base)+2)
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(d, k) }) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GOMAXPROCS="+backfillChildProcs, "GOMEMLIMIT="+backfillChildMemory)
}

func (b *Backfill) runChild(stopCtx context.Context, j backfillmeta.Job) {
	cmd := exec.Command(b.cfg.Exe, b.childArgs(j)...)
	cmd.Env = backfillEnv(b.cfg.Env)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	procinfo.Detach(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		b.backoff(j, 0, err.Error())
		return
	}
	if err := b.cfg.Start(cmd); err != nil {
		_ = stdin.Close()
		b.backoff(j, 0, err.Error())
		return
	}
	started := b.cfg.Now()
	b.mu.Lock()
	b.running, b.pid = &j, cmd.Process.Pid
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.running, b.pid = nil, 0
		b.mu.Unlock()
	}()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	exit, stopped := b.superviseChild(stopCtx, j, cmd, stdin, waited)
	if stopped {
		return
	}
	b.dispatch(j, exit, b.cfg.Now().Sub(started))
}

func (b *Backfill) superviseChild(stopCtx context.Context, j backfillmeta.Job, cmd *exec.Cmd, stdin io.Closer, waited <-chan error) (int, bool) {
	tick := time.NewTicker(b.cfg.WatchEvery)
	defer tick.Stop()
	closed := false
	closeStdin := func() {
		if !closed {
			closed = true
			_ = stdin.Close()
		}
	}
	defer closeStdin()
	for {
		select {
		case err := <-waited:
			return exitCodeOf(err), false
		case <-stopCtx.Done():
			closeStdin()
			b.drain(cmd, waited)
			return 0, true
		case <-b.nudge:
		case <-tick.C:
		}
		if b.superseded(j) {
			closeStdin()
			b.drain(cmd, waited)
			return 0, true
		}
	}
}

func (b *Backfill) superseded(j backfillmeta.Job) bool {
	cur, found, err := backfillmeta.LoadJob(b.cfg.StateDir, j.Account, j.Profile)
	if err != nil {
		return true
	}
	return !found || cur.Generation != j.Generation || cur.DesiredState != backfillmeta.DesiredRunning
}

func (b *Backfill) drain(cmd *exec.Cmd, waited <-chan error) {
	t := time.NewTimer(b.cfg.Drain)
	defer t.Stop()
	select {
	case <-waited:
		return
	case <-t.C:
	}
	_ = procinfo.KillGroup(cmd.Process)
	<-waited
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		if code := ee.ExitCode(); code >= 0 {
			return code
		}
	}
	return -1
}

func (b *Backfill) dispatch(j backfillmeta.Job, exit int, ran time.Duration) {
	switch exit {
	case BackfillExitComplete:
		b.clearHold(j)
	case BackfillExitUploadRunning:
		b.hold(j, &backfillHold{state: backfillmeta.StateYielded, waitLocks: true, until: b.cfg.Now().Add(backfillYieldGap)})
	case BackfillExitNotSetUp, BackfillExitSignedOut, BackfillExitAccount:
		b.pauseAuth(j, "sign-in or setup changed; sign in again with `terma setup`")
	case BackfillExitDeferred, BackfillExitYielded:
		b.clearHold(j)
		latest, found, err := backfillmeta.LoadJob(b.cfg.StateDir, j.Account, j.Profile)
		if err != nil {
			b.backoff(j, exit, err.Error())
		} else if found && latest.Generation == j.Generation && latest.DesiredState == backfillmeta.DesiredRunning {
			switch {
			case latest.NextAttemptAt.After(b.cfg.Now()):
				b.setScheduled(latest.NextAttemptAt)
			case exit == BackfillExitYielded:
				b.hold(j, &backfillHold{state: backfillmeta.StateYielded, waitLocks: true, until: b.cfg.Now().Add(backfillYieldGap)})
			default:
				b.hold(j, &backfillHold{state: backfillmeta.StateDeferredRetry, until: b.cfg.Now().Add(max(parseWindow(j.ActiveWindow), backfillDeferredMin))})
			}
		}
	default:
		if ran > backfillHealthyRun {
			b.clearHold(j)
		}
		b.backoff(j, exit, "")
	}
	b.logf("history backfill for profile %s exited %d after %s", j.Profile, exit, ran.Round(time.Second))
}

func (b *Backfill) pauseAuth(j backfillmeta.Job, reason string) {
	b.saveHold(j, &backfillHold{state: backfillmeta.StatePausedAuth, lastErr: reason, until: b.cfg.Now().Add(backfillAuthRecheck), onNudge: true})
}

func (b *Backfill) saveHold(j backfillmeta.Job, h *backfillHold) {
	if err := backfillmeta.SetWait(b.cfg.StateDir, j, h.state, h.until); err != nil {
		b.logf("history backfill: %v", err)
	}
	b.hold(j, h)
}

func (b *Backfill) backoff(j backfillmeta.Job, exit int, reason string) {
	n := b.holdFor(j).attempts
	delay := backfillBackoff[min(n, len(backfillBackoff)-1)]
	if reason == "" {
		reason = "the background upload stopped with exit code " + strconv.Itoa(exit)
	}
	b.saveHold(j, &backfillHold{state: backfillmeta.StateRetryBackoff, until: b.cfg.Now().Add(delay), attempts: n + 1, lastErr: reason})
}

func parseWindow(spec string) time.Duration {
	s := strings.TrimSpace(spec)
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour
		}
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0
	}
	return d
}
