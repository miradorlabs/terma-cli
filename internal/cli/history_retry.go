package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

type supervisedRetry struct {
	run       *supervisedRun
	phase     string
	deferrals int
}

func (s *supervisedRun) retry(phase string) *supervisedRetry {
	return &supervisedRetry{run: s, phase: phase, deferrals: min(max(0, s.job.OfflineDeferrals[phase]), history.MaxOfflineDeferrals)}
}

func (r *supervisedRetry) OfflineDeferrals() int {
	r.run.retryMu.Lock()
	defer r.run.retryMu.Unlock()
	return r.deferrals
}

func (r *supervisedRetry) Recovered() {
	s := r.run
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if r.deferrals == 0 || s.retryState != "" {
		return
	}
	if err := backfillmeta.ClearOffline(s.app.stateDir, s.job, r.phase); err == nil {
		r.deferrals = 0
	}
}

func (s *supervisedRun) siblingReady() bool {
	jobs, _ := backfillmeta.DiscoverWantedJobs(s.app.stateDir)
	now := time.Now()
	for _, j := range jobs {
		if j.Account == s.account && j.Profile == s.profile || j.NextAttemptAt.After(now) {
			continue
		}
		if j.CheckReady(s.app.stateDir, s.app.backfillJobReady) == nil {
			return true
		}
	}
	return false
}

func (r *supervisedRetry) DeferRetry(state string, wait time.Duration) error {
	s := r.run
	if !s.app.stateReady() {
		return historySetupLost(errTornDown)
	}
	until := time.Now().Add(wait)
	short := state == history.PauseStateThrottled && wait <= shortThrottleWait
	sibling := (short || s.independentRetry) && s.siblingReady()
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if s.retryState == "" && short && !sibling {
		return r.saveWait(state, until)
	}
	if until.After(s.retryAt) {
		s.retryState, s.retryAt = state, until
		s.retryErr = r.saveWait(state, until)
	} else if state == history.PauseStateOffline && s.retryErr == nil {
		s.retryErr = r.saveWait(state, until)
	}
	if s.independentRetry && s.retryErr == nil && !sibling {
		return &history.TransientError{Err: fmt.Errorf("background upload deferred until %s", s.retryAt.UTC().Format(time.RFC3339))}
	}
	s.cancel()
	return context.Canceled
}

func (r *supervisedRetry) saveWait(state string, until time.Time) error {
	s := r.run
	saved, err := backfillmeta.SetRetry(s.app.stateDir, s.job, state, until, r.phase, min(r.deferrals+1, history.MaxOfflineDeferrals))
	if !saved || err != nil {
		if _, found, loadErr := backfillmeta.LoadJob(s.app.stateDir, s.account, s.profile); loadErr != nil || !found {
			return supervisedValidityError(ExitNotSetUp)
		}
		if err == nil {
			return history.ErrYielded
		}
	}
	if err == nil && until.After(s.ownedUntil) {
		s.ownedUntil = until
	}
	return err
}
