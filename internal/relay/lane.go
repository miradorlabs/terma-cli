package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	unreadableRetry  = 3 * time.Second
	unreadablePoll   = 100 * time.Millisecond
	unreadableMemory = 10
	unreadableBrief  = 2 * unreadablePoll
)

const LaneFileName = "relay-lane.json"

const (
	maxFutureSkew = 2 * time.Minute
	warnInterval  = 10 * time.Minute
)

type persistedLane struct {
	Profile    string    `json:"profile"`
	Account    string    `json:"account"`
	Generation uint64    `json:"generation"`
	Since      time.Time `json:"since"`
}

type laneConfirm int

const (
	laneConfirmed laneConfirm = iota
	laneStale
	laneUncertain
)

type observed struct {
	account string
	gen     uint64
	since   time.Time
	idx     *laneIndex
	changes uint64
}

func (r *Relay) arrivalLane(ctx context.Context) (observed, string) {
	start := time.Now()
	startLane, startGen, startChanges := r.lanes.snapshot()
	r.mu.Lock()
	deadline := start.Add(r.unreadableRetry)
	if !r.unreadableAt.IsZero() && start.Sub(r.unreadableAt) < unreadableMemory*r.unreadableRetry {
		deadline = start.Add(min(unreadableBrief, r.unreadableRetry))
	}
	r.mu.Unlock()
	for retried := false; ; retried = true {
		o := r.observeOnce()
		switch o.account {
		case "":
			return r.lostLane(), lostSignedOut
		case sendas.AccountUnreadable:
		default:
			r.mu.Lock()
			r.unreadableAt = time.Time{}
			r.mu.Unlock()
			if retried && (o.changes != startChanges || startLane != "" && (startLane != o.account || startGen != o.gen)) {
				return r.lostLane(), lostUnreadable
			}
			return o, ""
		}
		wait := min(unreadablePoll, time.Until(deadline))
		if wait <= 0 {
			r.mu.Lock()
			r.unreadableAt = time.Now()
			r.mu.Unlock()
			return r.lostLane(), lostUnreadable
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return r.lostLane(), lostUnreadable
		case <-t.C:
		}
	}
}

func (r *Relay) lostLane() observed {
	if r.projects() {
		return observed{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return observed{idx: r.index}
}

type laneState struct {
	observeMu        sync.Mutex
	mu               sync.Mutex
	profile          string
	file, tokenFile  string
	last             string
	gen              uint64
	since            time.Time
	changes          uint64
	ticket           uint64
	applied          uint64
	persisted        persistedLane
	persistedMissing bool
	lastPersistWarn  time.Time
	lastClockWarn    time.Time
}

func (l *laneState) take() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ticket++
	return l.ticket
}

func (l *laneState) apply(ticket uint64, lane string, gen uint64) (before uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.applyLocked(ticket, lane, gen, time.Time{}, false)
}

func (l *laneState) applyLocked(ticket uint64, lane string, gen uint64, since time.Time, fenced bool) (before uint64) {
	before = l.changes
	if ticket > l.applied {
		l.applied = ticket
		if lane != l.last || gen != l.gen {
			l.last, l.gen, l.since = lane, gen, since
			l.changes++
			if fenced {
				l.persisted = persistedLane{Profile: l.profile, Account: lane, Generation: gen, Since: since}
			}
		}
	}
	return before
}

func (l *laneState) snapshot() (lane string, gen, changes uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last, l.gen, l.changes
}

func (r *Relay) fenced() bool { return r.lanes.file != "" && r.opts.SignIn != nil }

func (r *Relay) seedLane() {
	l := &r.lanes
	l.profile, l.file, l.tokenFile = r.opts.Profile, r.opts.LaneFile, r.opts.TokenFile
	if r.fenced() {
		var saved persistedLane
		data, err := os.ReadFile(l.file)
		if err == nil {
			err = json.Unmarshal(data, &saved)
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			l.persistedMissing = true
		case err != nil:
			r.warnf("relay: %s is unreadable (%v); this sign-in's telemetry starts now", l.file, err)
		case saved.Account == "" || saved.Since.IsZero():
			r.warnf("relay: %s names no account or start time; this sign-in's telemetry starts now", l.file)
		default:
			l.persisted = saved
		}
	}
	r.observeLane()
}

func (r *Relay) observeLane() { r.observeOnce() }

func (r *Relay) observeOnce() observed {
	l := &r.lanes
	l.observeMu.Lock()
	defer l.observeMu.Unlock()
	ticket := l.take()
	account, gen := r.lane()
	if account == "" || account == sendas.AccountUnreadable {
		return observed{account: account}
	}
	r.mu.Lock()
	l.mu.Lock()
	if l.last == account && l.gen == gen {
		l.applied = max(l.applied, ticket)
		o := observed{account, gen, l.since, r.index, l.changes}
		l.mu.Unlock()
		r.mu.Unlock()
		if r.fenced() {
			r.warnFutureCutoff(o.since)
		}
		return o
	}
	l.mu.Unlock()
	r.mu.Unlock()
	since, err := r.activate(account, gen)
	if err != nil {
		return observed{account: sendas.AccountUnreadable}
	}
	r.mu.Lock()
	l.mu.Lock()
	prev := l.last
	before := l.applyLocked(ticket, account, gen, since, r.fenced())
	if prev != "" && r.fenced() {
		r.index = newLaneIndex()
	}
	o := observed{account, gen, since, r.index, before}
	l.mu.Unlock()
	r.mu.Unlock()
	return o
}

func (r *Relay) activate(account string, gen uint64) (time.Time, error) {
	if !r.fenced() {
		return time.Time{}, nil
	}
	l := &r.lanes
	now := r.opts.Now().UTC()
	saved := l.persisted
	if saved.Account == account && saved.Profile == l.profile && saved.Generation == gen && !saved.Since.IsZero() {
		r.warnFutureCutoff(saved.Since)
		return saved.Since, nil
	}
	since := now
	if l.persistedMissing {
		since = tokenSeedTime(l.tokenFile, now)
	}
	if err := config.WriteJSON(l.file, persistedLane{Profile: l.profile, Account: account, Generation: gen, Since: since}, 0o600); err != nil {
		l.mu.Lock()
		warn := l.lastPersistWarn.IsZero() || now.Sub(l.lastPersistWarn) >= warnInterval
		if warn {
			l.lastPersistWarn = now
		}
		l.mu.Unlock()
		if warn {
			r.warnf("relay: cannot save %s (%v); no telemetry is collected until it can be written", l.file, err)
		}
		return time.Time{}, err
	}
	l.mu.Lock()
	l.lastPersistWarn = time.Time{}
	l.persistedMissing = false
	l.mu.Unlock()
	return since, nil
}

func tokenSeedTime(file string, now time.Time) time.Time {
	if file == "" {
		return now
	}
	fi, err := os.Stat(file)
	if err != nil {
		return now
	}
	if mt := fi.ModTime(); mt.UnixNano() > 0 && !mt.After(now) {
		return mt.UTC()
	}
	return now
}

func (r *Relay) warnFutureCutoff(since time.Time) {
	now := r.opts.Now().UTC()
	if !since.After(now.Add(maxFutureSkew)) {
		return
	}
	l := &r.lanes
	l.mu.Lock()
	if !l.lastClockWarn.IsZero() && now.Sub(l.lastClockWarn) < warnInterval {
		l.mu.Unlock()
		return
	}
	l.lastClockWarn = now
	l.mu.Unlock()
	r.warnf("relay: this sign-in's telemetry starts at %s, ahead of this machine's clock, so nothing is collected until then. "+
		"To collect sooner, close every agent opened before the account switch, delete %s, then run `terma teardown` and `terma setup`",
		since.Format(time.RFC3339), l.file)
}

func (r *Relay) staleLane(account string, gen uint64) bool {
	if !r.fenced() {
		return false
	}
	r.lanes.mu.Lock()
	defer r.lanes.mu.Unlock()
	return r.lanes.last != "" && (r.lanes.last != account || r.lanes.gen != gen)
}

func (r *Relay) confirmLane(account string, gen uint64) laneConfirm {
	o := r.observeOnce()
	switch {
	case o.account == "" || o.account == sendas.AccountUnreadable:
		return laneUncertain
	case o.account != account || o.gen != gen:
		return laneStale
	}
	return laneConfirmed
}

func (r *Relay) bindable(p *part) laneConfirm {
	if r.testAfterJudge != nil {
		r.testAfterJudge()
	}
	if !r.fenced() || p.lost != "" {
		return laneConfirmed
	}
	return r.confirmLane(p.account, p.gen)
}

func (r *Relay) lane() (string, uint64) {
	if r.opts.SignIn == nil {
		return sendas.NoPersonLane, 0
	}
	return r.opts.SignIn.Lane()
}

func (r *Relay) account() string {
	if r.opts.SignIn == nil {
		return sendas.NoPersonLane
	}
	return r.opts.SignIn.Account()
}

func (r *Relay) mayLeave(rt route, serverKey bool) bool {
	return r.mayLeaveAccount(rt.account, serverKey)
}
func (r *Relay) mayLeaveAccount(account string, serverKey bool) bool {
	if serverKey {
		return account == sendas.NoPersonLane
	}
	return auth.ValidAccountKey(account) && account == r.account()
}
func (r *Relay) laneActive(account string) bool {
	return r.account() == account && (account == sendas.NoPersonLane || auth.ValidAccountKey(account))
}
