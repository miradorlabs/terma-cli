package relay

import (
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const procPrefix = "proc:"

func procKey(pid int) string { return procPrefix + strconv.Itoa(pid) }

const (
	maxProcs        = 4096
	maxProcSessions = 256
)

const exitGrace = 10 * time.Second

type procState struct {
	sessions map[string]bool
	overflow bool
	lastSeen time.Time
	exitedAt time.Time
}

func (r *Relay) decideExited(idx *laneIndex, pid int, at time.Time, narrow bool, lane string) (claim.Claim, Policy, string, bool, attribution) {
	session, why := r.exitedSessionIn(idx, pid)
	if session == "" {
		return claim.Claim{}, Policy{}, why, false, attribution{}
	}
	c, pol, why, ok := r.decideClaimed(session, pid, at, narrow, lane)
	if !ok {
		return claim.Claim{}, Policy{}, why, false, attribution{}
	}
	return c, pol, "", true, attribution{how: semconv.TermaRelayAttributionProcess, session: session}
}

func (r *Relay) exitedSessionIn(idx *laneIndex, pid int) (string, string) {
	if idx == nil {
		return "", whyProcessIdle
	}
	r.mu.Lock()
	st := idx.procs[pid]
	var sessions []string
	var exited time.Time
	overflow := false
	if st != nil {
		for s := range st.sessions {
			sessions = append(sessions, s)
		}
		exited, overflow = st.exitedAt, st.overflow
	}
	r.mu.Unlock()
	switch {
	case st == nil || len(sessions) == 0:
		return "", whyProcessIdle
	case exited.IsZero() || r.opts.Now().Sub(exited) < exitGrace:
		return "", whyProcessRunning
	case overflow || len(sessions) != 1:
		return "", whyAmbiguous
	}
	return sessions[0], ""
}

func procOf(key string) (int, bool) {
	p, ok := strings.CutPrefix(key, procPrefix)
	if !ok {
		return 0, false
	}
	n, _ := strconv.Atoi(p)
	return n, true
}

func (r *Relay) collectsNone(pid int, at time.Time) bool {
	return r.collectsNoneIn(r.currentIndex(), pid, at)
}

func (r *Relay) collectsNoneIn(idx *laneIndex, pid int, at time.Time) bool {
	if idx == nil {
		return false
	}
	r.mu.Lock()
	st := idx.procs[pid]
	var sessions []string
	if st != nil && !st.overflow {
		for s := range st.sessions {
			sessions = append(sessions, s)
		}
	}
	r.mu.Unlock()
	for _, s := range sessions {
		c, ok := r.lookup(s)
		if !ok {
			return false
		}
		if c, ok = c.At(pid, at); !ok || c.ProjectID != "" || c.Kind != "" {
			return false
		}
	}
	return len(sessions) > 0
}

func (r *Relay) learnProcess(pid int, session string) {
	r.learnProcessIn(r.currentIndex(), pid, session)
}

func (r *Relay) learnProcessIn(idx *laneIndex, pid int, session string) {
	if idx == nil || pid == 0 || session == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	st := idx.procs[pid]
	if st == nil {
		if len(idx.procs) >= maxProcs {
			r.stats.add("process_index_full", 1)
			return
		}
		st = &procState{sessions: map[string]bool{}}
		idx.procs[pid] = st
	}
	st.lastSeen = r.opts.Now()
	if !st.sessions[session] {
		if len(st.sessions) >= maxProcSessions {
			st.overflow = true
			return
		}
		st.sessions[session] = true
	}
}

func (r *Relay) watchProcesses(now time.Time) {
	alive := r.opts.ProcessAlive
	r.mu.Lock()
	defer r.mu.Unlock()
	for pid, st := range r.index.procs {
		switch {
		case !st.exitedAt.IsZero():
			if now.Sub(st.exitedAt) > 2*r.opts.TraceHold {
				delete(r.index.procs, pid)
			}
		case alive != nil && !alive(pid):
			st.exitedAt = now
		case now.Sub(st.lastSeen) > 2*r.opts.TraceHold:
			delete(r.index.procs, pid)
		}
	}
}
