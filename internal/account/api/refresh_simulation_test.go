package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

const (
	simulationSeed  = 20261222
	simulationRuns  = 40
	simulationSteps = 12
)

type step struct {
	kind      string
	sleep     time.Duration
	faults    []fault
	outage    bool
	peerAfter time.Duration
	expiresIn int
}

func randomSteps(rng *rand.Rand) []step {
	pick := func(d ...time.Duration) time.Duration { return d[rng.IntN(len(d))] }
	left := fakeSessionLife - 2*24*time.Hour
	spend := func(d time.Duration) time.Duration {
		d = min(d, left)
		left -= d
		return d
	}
	var steps []step
	for range simulationSteps {
		switch n := rng.IntN(100); {
		case n < 60:
			s := step{kind: "refresh", expiresIn: []int{30, 3600}[rng.IntN(2)], outage: rng.IntN(10) == 0, peerAfter: -1}
			if peer := rng.IntN(4) == 0; peer {
				s.peerAfter = pick(0, time.Second, 20*time.Second)
			}
			for range rng.IntN(4) {
				f := fault{kind: []string{"", "answer lost", "answer lost", "request lost", "503", "429", "offline", "asleep before sending",
					"killed after the answer", "killed before the answer"}[rng.IntN(10)]}
				if s.peerAfter < 0 && rng.IntN(3) == 0 {
					f.sleep = spend(pick(30*time.Second, 47*time.Second, 10*time.Minute, 24*time.Hour))
				}
				s.faults = append(s.faults, f)
			}
			steps = append(steps, s)
		case n < 85:
			steps = append(steps, step{kind: "sleep", sleep: spend(pick(5*time.Second, 47*time.Second, 2*time.Minute, 10*time.Minute, 2*time.Hour, 3*24*time.Hour))})
		case n < 98:
			steps = append(steps, step{kind: "server version"})
		default:
			steps = append(steps, step{kind: "session ended"})
		}
	}
	return steps
}

type refreshRule func(ctx context.Context, c *Client) error

func currentRule(ctx context.Context, c *Client) error { return c.Refresh(ctx) }

func deleteAtTheBudgetRule(ctx context.Context, c *Client) error {
	return auth.Locked(ctx, c.dir, func(tx *auth.Tx) error {
		current, err := tx.Load(c.profile)
		if err != nil {
			return err
		}
		c.replace(current)
		if !current.Expired() {
			return nil
		}
		return c.redeemOrDelete(tx, current)
	})
}

func (c *Client) redeemOrDelete(tx *auth.Tx, current *auth.Credential) error {
	first := current.RefreshInDoubtSince
	started := time.Now()
	clean, superseded := first.IsZero(), false
	startedInDoubt := !clean
	if clean {
		first = started.Round(0)
	}
	for {
		if !clean && !withinBudget(started, first, startedInDoubt, 0) {
			return c.endSignIn(tx, current)
		}
		var markErr error
		var marked atomic.Bool
		onConnect := func() {
			current, markErr = c.markInDoubt(tx, current, first)
			marked.Store(markErr == nil)
		}
		mayBeSent := func() bool { return marked.Load() && withinBudget(started, first, startedInDoubt, 0) }
		attempt, cancel := context.WithDeadline(context.Background(), first.Add(refreshAttemptBudget))
		resp, err := c.postToken(attempt, onConnect, mayBeSent, tokenPath, tokenRequest{GrantType: "refresh_token", RefreshToken: current.RefreshToken})
		cancel()
		if markErr != nil {
			return markErr
		}
		switch kind, wait := classifyRefresh(err); kind {
		case refreshRotated:
			return c.keepRotation(tx, current, c.credentialFrom(resp))
		case refreshOver:
			return c.endSignIn(tx, current)
		case refreshSuperseded:
			clean = false
			if superseded || !withinBudget(started, first, startedInDoubt, 0) {
				return c.endSignIn(tx, current)
			}
			superseded = true
		case refreshInDoubt:
			clean = false
			wait, ok := retryWait(started, first, startedInDoubt, wait)
			if !ok {
				return c.endSignIn(tx, current)
			}
			time.Sleep(wait)
		default:
			if !clean && errors.Is(err, errPastBudget) {
				return c.endSignIn(tx, current)
			}
			if !clean && retryable(err) {
				if wait, ok := retryWait(started, first, startedInDoubt, cmp.Or(retryAfterOf(err), defaultRetryAfter)); ok {
					time.Sleep(wait)
					continue
				}
			}
			return c.settle(tx, current, clean, err)
		}
	}
}

type outcome struct {
	signedOut, sessionEnded     bool
	reuses, lateToOld, recovers int
	unrecovered                 error
}

func simulate(t *testing.T, steps []step, refresh refreshRule) (out outcome) {
	t.Helper()
	srv := newRotationServer()
	dir := signedInDir(t, expiredPair())
	stored := func() bool {
		_, err := auth.LoadCredential(dir, config.DefaultProfile)
		if err != nil && !errors.Is(err, auth.ErrNotLoggedIn) {
			t.Fatal(err)
		}
		return err == nil
	}
	ended := false
	transport := &faultyTransport{srv: srv}
	process := startProcess(t, dir, transport)
	for _, s := range steps {
		switch s.kind {
		case "sleep":
			time.Sleep(s.sleep)
		case "server version":
			srv.older = !srv.older
		case "session ended":
			srv.revoked, ended = true, true
		case "refresh":
			srv.expiresIn = s.expiresIn
			transport.faults, transport.always = s.faults, nil
			if s.outage {
				transport.always = &fault{kind: "503"}
			}
			var wg sync.WaitGroup
			if s.peerAfter >= 0 {
				peer := startProcess(t, dir, http.RoundTripper(&faultyTransport{srv: srv}))
				wg.Go(func() {
					time.Sleep(s.peerAfter)
					_ = refresh(context.Background(), peer)
				})
			}
			_ = refresh(context.Background(), process)
			wg.Wait()
		}
		if !stored() {
			break
		}
		if transport.dead {
			transport = &faultyTransport{srv: srv}
			process = startProcess(t, dir, transport)
		}
	}
	srv.older, transport.faults, transport.always = false, nil, nil
	if stored() {
		time.Sleep(2 * time.Hour)
		out.unrecovered = refresh(context.Background(), process)
	}
	out.signedOut, out.sessionEnded = !stored(), ended
	out.reuses, out.lateToOld, out.recovers = srv.reuses, srv.lateToOld, srv.count(recoverPath)
	return out
}

func TestRandomInterruptionsNeverSignOut(t *testing.T) {
	runs := simulationRuns
	if asked, err := strconv.Atoi(os.Getenv("TERMA_SIMULATION_RUNS")); err == nil {
		runs = asked
	}
	var mu sync.Mutex
	var recovers, wrong, oldWrong int
	t.Run("runs", func(t *testing.T) {
		const shards = 8
		for shard := range shards {
			t.Run(fmt.Sprint(shard), func(t *testing.T) {
				t.Parallel()
				for run := shard; run < runs; run += shards {
					steps := randomSteps(rand.New(rand.NewPCG(simulationSeed, uint64(run))))
					var now, old outcome
					synctest.Test(t, func(t *testing.T) { now = simulate(t, steps, currentRule) })
					synctest.Test(t, func(t *testing.T) { old = simulate(t, steps, deleteAtTheBudgetRule) })
					switch {
					case now.reuses != 0 || now.lateToOld != 0:
						t.Errorf("run %d: %d reuses, %d tokens in doubt sent to the refresh route past the budget: %+v", run, now.reuses, now.lateToOld, steps)
					case now.sessionEnded && !now.signedOut:
						t.Errorf("run %d: still signed in after the server ended the session: %+v", run, steps)
					case !now.sessionEnded && (now.signedOut || now.unrecovered != nil):
						t.Errorf("run %d: signed out %v, last refresh %v: %+v", run, now.signedOut, now.unrecovered, steps)
					}
					mu.Lock()
					recovers += now.recovers
					if now.signedOut && !now.sessionEnded {
						wrong++
					}
					if old.signedOut && !old.sessionEnded {
						oldWrong++
					}
					mu.Unlock()
				}
			})
		}
	})
	t.Logf("seed %d, %d runs of %d steps, %d recover requests: signed out of a live session in %d runs, against %d when the sign-in is deleted at the budget",
		simulationSeed, runs, simulationSteps, recovers, wrong, oldWrong)
	if oldWrong == 0 || recovers == 0 {
		t.Fatal("the runs never reach the case they are for")
	}
}
