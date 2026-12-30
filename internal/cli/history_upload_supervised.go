package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	yieldPoll          = 100 * time.Millisecond
	yieldGrace         = 300 * time.Millisecond
	rotationSettlePoll = 50 * time.Millisecond
	rotationSettleWait = api.RefreshBudget + 2*secret.WriteTimeout
	shortThrottleWait  = 5 * time.Second
	statusWriteTimeout = 5 * time.Second
)

var errDiscoveryHome = errors.New("the background service cannot verify the original home folder. Run `terma history upload` in the foreground or queue it again from the service's home folder")

type supervisedRun struct {
	app      *App
	job      backfillmeta.Job
	account  string
	profile  string
	cancel   context.CancelFunc
	finished chan struct{}
	yielded  atomic.Bool

	mu          sync.Mutex
	release     func()
	releaseOnce sync.Once
	fence       func()
	exit        int
	exitSet     bool

	retryMu    sync.Mutex
	retryState string
	retryAt    time.Time
	retryErr   error
}

func (app *App) runHistoryUploadSupervised(cmd *cobra.Command, args historyUploadArgs) error {
	if !app.stateReady() {
		return exitWith(ExitNotSetUp)
	}
	cfg, err := app.loadConfig()
	if err != nil {
		return exitWith(ExitNotSetUp)
	}
	lane := app.profileLane(cfg)
	job, code := app.validateSupervisedJob(args, cfg.Environment, cfg.Project, cfg.ServerKeyAuthURL, cfg.ServerKeySignIn, lane, cfg.ProfileName)
	if code != 0 {
		return exitWith(code)
	}
	if job.NextAttemptAt.After(time.Now()) {
		return exitWith(ExitYielded)
	}
	lowPriority := procinfo.SetLowPriority
	if app.lowPriority != nil {
		lowPriority = app.lowPriority
	}
	_ = lowPriority()
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()
	run := &supervisedRun{app: app, job: job, account: lane, profile: cfg.ProfileName, cancel: cancel, finished: make(chan struct{})}
	child := historyUploadArgs{
		since:        cmpOr(job.DesiredSince, defaultHistorySince),
		activeWindow: cmpOr(job.ActiveWindow, defaultHistoryActiveWindow),
		retryFailed:  job.RetryFailed,
		offlineWait:  job.OfflineWait,
		harnesses:    job.Harnesses,
		maxRate:      job.MaxRate,
		expectUser:   job.ExpectUser,
		sup:          run,
	}
	sig := run.yieldSignal()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		run.watchYield(ctx, sig)
	}()
	err = app.runHistoryUpload(cmd, ctx, child, nil)
	close(run.finished)
	<-watched
	run.releaseLock()
	if _, ok := errors.AsType[exitError](err); ok || err == nil {
		return err
	}
	fmt.Fprintln(cmd.ErrOrStderr(), "terma history upload:", err)
	return run.result(mapHistoryUploadError(err))
}

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func (app *App) validateSupervisedJob(args historyUploadArgs, env, project, serverKeyAuthURL string, serverKeySignIn bool, lane, profile string) (backfillmeta.Job, int) {
	if args.expectAccount == "" || lane != args.expectAccount {
		return backfillmeta.Job{}, ExitAccountMismatch
	}
	job, found, err := backfillmeta.LoadJob(app.stateDir, lane, profile)
	if err != nil || !found {
		return backfillmeta.Job{}, ExitNotSetUp
	}
	if job.Generation != args.jobGen || job.DesiredState != backfillmeta.DesiredRunning {
		return job, ExitYielded
	}
	serverKey := serverKeySignIn || lane == sendas.NoPersonLane
	if job.Environment != env || job.ServerKey != serverKey {
		return job, ExitAccountMismatch
	}
	if serverKey && (job.ServerKeyProject != project || job.ServerKeyAuthURL != serverKeyAuthURL) {
		return job, ExitAccountMismatch
	}
	return job, 0
}

func captureDiscoveryEnv(keys []string) map[string]string {
	env := make(map[string]string, len(keys))
	for _, k := range keys {
		env[k] = os.Getenv(k)
	}
	return env
}

func applyDiscoveryJob(job backfillmeta.Job, allowed []string, sources []agents.HistorySource) error {
	home, err := os.UserHomeDir()
	trim := func(path string) string { return strings.TrimRight(filepath.ToSlash(path), "/") }
	if err != nil || !filepath.IsAbs(job.DiscoveryHome) || !filepath.IsAbs(home) || trim(job.DiscoveryHome) != trim(home) {
		return &historyError{code: historyErrFailed, exit: ExitIncomplete, err: errDiscoveryHome}
	}
	applyDiscoveryEnv(job.DiscoveryEnv, allowed)
	if filepath.IsAbs(job.DiscoveryCwd) && os.Chdir(job.DiscoveryCwd) == nil {
		return nil
	}
	for _, src := range sources {
		if agents.HistoryNeedsCwd(src) {
			err := fmt.Errorf("cannot resolve relative %s history paths because the original folder is unavailable. Restore it or run `terma history upload --background` again", src.Name())
			return &historyError{code: historyErrFailed, exit: ExitIncomplete, err: err}
		}
	}
	return nil
}

func applyDiscoveryEnv(env map[string]string, allowed []string) {
	for _, k := range allowed {
		if v := env[k]; v != "" {
			_ = os.Setenv(k, v)
		} else {
			_ = os.Unsetenv(k)
		}
	}
}

func (s *supervisedRun) stillValid() error {
	if !s.app.stateReady() {
		return historySetupLost(errTornDown)
	}
	cfg, err := s.app.loadConfig()
	if err != nil {
		return err
	}
	lane := s.app.profileLane(cfg)
	args := historyUploadArgs{expectAccount: s.account, jobGen: s.job.Generation}
	_, code := s.app.validateSupervisedJob(args, cfg.Environment, cfg.Project, cfg.ServerKeyAuthURL, cfg.ServerKeySignIn, lane, cfg.ProfileName)
	return supervisedValidityError(code)
}

func supervisedValidityError(code int) error {
	switch code {
	case 0:
		return nil
	case ExitAccountMismatch:
		return &history.AccountChangedError{Err: accountChanged("")}
	case ExitYielded:
		return history.ErrYielded
	default:
		return historySetupLost(errors.New("the background upload job is missing or unreadable"))
	}
}

func (s *supervisedRun) apply(opts *history.Options) {
	opts.Supervised = true
	opts.JobGeneration = s.job.Generation
	opts.FirstGeneration = s.job.FirstGeneration
	opts.JobQueuedAt = s.job.QueuedAt
	opts.InfiniteOffline = true
	opts.InfiniteThrottle = true
	opts.DiscoverWorkers = 1
	opts.AcquireLock = s.acquireLock
	opts.OnStoreOpened = s.storeOpened
	opts.BeforeDiscover = func(sources []agents.HistorySource) error {
		return applyDiscoveryJob(s.job, agents.HistoryEnvKeys(s.app.agents.All()), sources)
	}
	opts.GivenUp = givenUp(s.job.Refused, time.Now())
	opts.OnFinish = s.finish
}

func (s *supervisedRun) acquireLock() (func(), error) {
	release, err := backfillmeta.AcquireBackground(s.app.stateDir, s.account, s.profile)
	switch {
	case errors.Is(err, backfillmeta.ErrYield):
		s.yielded.Store(true)
		return nil, history.ErrYielded
	case errors.Is(err, backfillmeta.ErrBusy):
		return nil, history.ErrUploadRunning
	case err != nil:
		return nil, err
	}
	s.mu.Lock()
	s.release = release
	s.mu.Unlock()
	return s.releaseLock, nil
}

func (s *supervisedRun) releaseLock() {
	s.mu.Lock()
	release := s.release
	s.mu.Unlock()
	if release != nil {
		s.releaseOnce.Do(release)
	}
}

func (s *supervisedRun) storeOpened(fenceAndClose func()) {
	s.mu.Lock()
	s.fence = fenceAndClose
	s.mu.Unlock()
}

func (s *supervisedRun) yieldSignal() <-chan struct{} {
	if s.app.supervisedYield != nil {
		return s.app.supervisedYield()
	}
	ch := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(ch)
	}()
	return ch
}

func (s *supervisedRun) watchYield(ctx context.Context, sig <-chan struct{}) {
	tick := time.NewTicker(yieldPoll)
	defer tick.Stop()
	for {
		select {
		case <-s.finished:
			return
		case <-ctx.Done():
			return
		case <-sig:
			s.yield()
			return
		case <-tick.C:
			if backfillmeta.IntentBusy(s.app.stateDir, s.account, s.profile) {
				s.yield()
				return
			}
		}
	}
}

func (s *supervisedRun) yield() {
	if s.yielded.Swap(true) {
		return
	}
	s.cancel()
	go s.watchdog()
}

func (s *supervisedRun) watchdog() {
	t := time.NewTimer(yieldGrace)
	defer t.Stop()
	select {
	case <-s.finished:
		return
	case <-t.C:
	}
	if !api.RotationActive() {
		s.hardExit(ExitYielded)
		return
	}
	s.mu.Lock()
	fence := s.fence
	s.mu.Unlock()
	if fence != nil {
		fence()
	}
	s.releaseLock()
	deadline := time.Now().Add(rotationSettleWait)
	for api.RotationActive() && time.Now().Before(deadline) {
		select {
		case <-s.finished:
			return
		case <-time.After(rotationSettlePoll):
		}
	}
	s.hardExit(ExitYielded)
}

func (s *supervisedRun) hardExit(code int) {
	if s.app.exitProcess != nil {
		s.app.exitProcess(code)
		return
	}
	os.Exit(code)
}

func (s *supervisedRun) finish(ctx context.Context, status history.StatusStore, sum history.Summary, uploadErr error) error {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusWriteTimeout)
	defer cancel()
	var prev backfillmeta.Status
	var found bool
	if status != nil {
		prev, found, _ = status.ReadBackfillStatus(wctx)
	}
	yielded := s.yielded.Load() || errors.Is(s.retryErr, history.ErrYielded)
	out := decideSupervisedOutcome(sum, uploadErr, yielded, prev, found, s.job.Generation)
	window, _ := parseHistoryActiveWindow(s.job.ActiveWindow)
	wait := max(window, time.Hour)
	if !sum.FinishPendingSince.IsZero() && (out.idle || out.state == backfillmeta.StateDeferredRetry) {
		if out.idle {
			wait = 0
		}
		switch age := time.Since(sum.FinishPendingSince); {
		case age < 15*time.Minute:
			wait = max(wait, 15*time.Minute)
		case age < 75*time.Minute:
			wait = max(wait, time.Hour)
		default:
			wait = max(wait, 6*time.Hour)
		}
		out.state, out.exit, out.idle = backfillmeta.StateDeferredRetry, ExitRetryDeferred, false
		out.lastError = strings.TrimSpace(out.lastError + " Waiting to deliver the upload finish.")
	}
	complete := uploadErr == nil && !yielded && !sum.Interrupted && s.retryState == ""
	now := time.Now()
	refused := refusals(s.job.Refused, sum, complete, now)
	switch waiting := len(refused) > len(givenUp(refused, now)); {
	case uploadErr != nil && out.idle:
		refused = nil
	case uploadErr == nil && len(refused) > 0:
		out.lastError = cmp.Or(out.lastError, lastRefusal(refused))
		if waiting && (out.idle || out.state == backfillmeta.StateDeferredRetry) {
			out.state, out.exit, out.idle = backfillmeta.StateDeferredRetry, ExitRetryDeferred, false
			wait = min(wait, refusedRetry)
		}
	}
	if s.retryState != "" && !yielded {
		out = supervisedOutcome{state: s.retryState, exit: ExitYielded}
		if s.retryErr != nil {
			out.state, out.lastError, out.exit = supervisedErrorState(s.retryErr), s.retryErr.Error(), supervisedErrorExit(s.retryErr)
		}
		out = withDroppedWarning(out, sum, prev, found, s.job.Generation)
	}
	if status == nil {
		return uploadErr
	}
	next, _ := s.job.Status(prev)
	if next.StartedAt.IsZero() {
		next.StartedAt = time.Now().UTC()
	}
	next.State, next.LastError = out.state, out.lastError
	next.DeferredFingerprint, next.DeferredPasses = out.fingerprint, out.passes
	next.UpdatedAt = time.Now().UTC()
	next.WorkerPID, next.CurrentRateBps = 0, 0
	next.SessionsFailed = max(next.SessionsFailed, countFailed(sum))
	err := status.WriteBackfillStatus(wctx, next)
	if err == nil {
		err = backfillmeta.SetRefused(s.app.stateDir, s.job, refused)
	}
	if err == nil {
		switch {
		case out.idle:
			_, err = backfillmeta.MarkIdleIf(s.app.stateDir, s.account, s.profile, s.job.Generation)
		case out.state == backfillmeta.StateDeferredRetry:
			err = backfillmeta.SetWait(s.app.stateDir, s.job, out.state, next.UpdatedAt.Add(wait))
		}
	}
	if err != nil {
		out.exit = ExitIncomplete
	}
	s.mu.Lock()
	s.exit, s.exitSet = out.exit, true
	s.mu.Unlock()
	return err
}

func countFailed(sum history.Summary) int {
	n := 0
	for _, f := range sum.Failed {
		if !f.Previously {
			n++
		}
	}
	return n
}

func (s *supervisedRun) result(err error) error {
	if s.yielded.Load() || errors.Is(err, history.ErrYielded) {
		return exitWith(ExitYielded)
	}
	if s.retryState != "" && errors.Is(err, context.Canceled) {
		if !s.exitSet {
			return exitWith(ExitIncomplete)
		}
		return exitWith(s.exit)
	}
	if he, ok := errors.AsType[*historyError](err); ok {
		return exitWith(he.exit)
	}
	if _, ok := errors.AsType[*history.AccountChangedError](err); ok {
		return exitWith(ExitAccountMismatch)
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	code, set := s.exit, s.exitSet
	s.mu.Unlock()
	if !set || code == 0 {
		return nil
	}
	return exitWith(code)
}
