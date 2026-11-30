package relay

import (
	"context"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	unreadableRetry  = 3 * time.Second
	unreadablePoll   = 100 * time.Millisecond
	unreadableMemory = 10
	unreadableBrief  = 2 * unreadablePoll
)

func (r *Relay) arrivalLane(ctx context.Context) (lane, lost string) {
	start := time.Now()
	startLane, startGen, startChanges := r.lanes.snapshot()
	r.mu.Lock()
	deadline := start.Add(r.unreadableRetry)
	if !r.unreadableAt.IsZero() && start.Sub(r.unreadableAt) < unreadableMemory*r.unreadableRetry {
		deadline = start.Add(min(unreadableBrief, r.unreadableRetry))
	}
	r.mu.Unlock()
	for retried := false; ; retried = true {
		ticket := r.lanes.take()
		switch account, gen := r.lane(); account {
		case "":
			return "", lostSignedOut
		case sendas.AccountUnreadable:
		default:
			changes := r.lanes.apply(ticket, account, gen)
			r.mu.Lock()
			r.unreadableAt = time.Time{}
			r.mu.Unlock()
			if retried && (changes != startChanges || startLane != "" && (startLane != account || startGen != gen)) {
				return "", lostUnreadable
			}
			return account, ""
		}
		wait := min(unreadablePoll, time.Until(deadline))
		if wait <= 0 {
			r.mu.Lock()
			r.unreadableAt = time.Now()
			r.mu.Unlock()
			return "", lostUnreadable
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return "", lostUnreadable
		case <-t.C:
		}
	}
}

type laneState struct {
	mu      sync.Mutex
	last    string
	gen     uint64
	changes uint64
	ticket  uint64
	applied uint64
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
	before = l.changes
	if ticket > l.applied {
		l.applied = ticket
		if lane != l.last || gen != l.gen {
			l.last, l.gen = lane, gen
			l.changes++
		}
	}
	return before
}

func (l *laneState) snapshot() (lane string, gen, changes uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last, l.gen, l.changes
}

func (r *Relay) seedLane() {
	ticket := r.lanes.take()
	if lane, gen := r.lane(); lane != "" && lane != sendas.AccountUnreadable {
		r.lanes.apply(ticket, lane, gen)
	}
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
