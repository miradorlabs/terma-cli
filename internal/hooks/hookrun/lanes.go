package hookrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func (e Env) store(dir string) *session.Store {
	s := session.Open(dir)
	s.Bind(laneName(e.lane()))
	return s
}

func laneName(l spool.Lane) string {
	if l.NoPerson {
		return sendas.NoPersonLane
	}
	return l.Account
}

func (r *Repo) parking() *session.Store {
	return session.Open(filepath.Join(r.GitDir, project.GitStoreDir))
}

const (
	parkedEvents = "events"
	parkedPushes = "pushes"
	parkedLosses = "losses"
)

func (e Env) park(r *Repo, name string, v any) bool {
	if r == nil || r.GitDir == "" {
		return false
	}
	line, err := json.Marshal(v)
	if err == nil {
		err = r.parking().Park(name, append(line, '\n'))
	}
	if err != nil {
		e.Logf("park %s: %v", name, err)
		return false
	}
	return true
}

const LostNoDestination = "no_destination"

func (e Env) Unpark(r *Repo) bool { return r != nil && e.unpark(r) }

func (e Env) unpark(r *Repo) bool {
	if r.GitDir == "" {
		return true
	}
	e.unparkPushes(r)
	if e.Spool == nil {
		return false
	}
	parking := r.parking()
	done := true
	if err := parking.Take(parkedLosses, e.Spool.ImportLosses); err != nil {
		e.Logf("unpark losses: %v", err)
		done = false
	}
	moved := false
	err := parking.Unpark(parkedEvents, func(lines []byte) error {
		var events []spool.Event
		noDest := 0
		for line := range bytes.Lines(lines) {
			var ev spool.Event
			if json.Unmarshal(line, &ev) != nil {
				continue
			}
			if e.Routing != nil && ev.Enrollment == "" {
				noDest++
			} else {
				events = append(events, ev)
			}
		}
		if moved = len(events) > 0; moved {
			if err := e.Spool.AppendAsCollected(events...); err != nil {
				return err
			}
		}
		return e.countUnparkNoDest(r, moved, noDest)
	})
	if err != nil {
		e.Logf("unpark events: %v", err)
		return false
	}
	if moved && e.Flush != nil {
		e.Flush()
	}
	return done
}

func (e Env) countUnparkNoDest(r *Repo, kept bool, n int) error {
	if n == 0 {
		return nil
	}
	if kept {
		e.CountLost(r, LostNoDestination, n)
		return nil
	}
	if e.Spool == nil {
		return errors.New("no spool for no_destination loss count")
	}
	return e.Spool.CountLost(LostNoDestination, n)
}

func (e Env) emitRecord(r *Repo, ev spool.Event, accounts []string) bool {
	if e.lostOutside(r, 1) {
		return true
	}
	lane, ok := recordLane(e.lane(), accounts)
	if !ok {
		e.CountLost(r, sendas.LostAmbiguousPush, 1)
		return true
	}
	ev = e.stampFor(r, ev)
	ev.Account, ev.NoPerson = lane.Account, lane.NoPerson
	if e.Routing == nil {
		e.claimForRelay(r, ev, true)
	}
	return e.emitOrPark(r, ev)
}

func recordLane(own spool.Lane, accounts []string) (lane spool.Lane, ok bool) {
	if slices.Contains(accounts, sendas.AccountUnreadable) {
		return spool.Lane{}, false
	}
	if own.Lost == "" {
		for _, a := range accounts {
			if a != "" && a != laneName(own) {
				return spool.Lane{}, false
			}
		}
		return own, true
	}
	if len(accounts) == 0 {
		return spool.Lane{}, false
	}
	for _, a := range accounts {
		if a == "" || a != accounts[0] {
			return spool.Lane{}, false
		}
	}
	if accounts[0] == sendas.NoPersonLane {
		return spool.Lane{NoPerson: true}, true
	}
	return spool.Lane{Account: accounts[0]}, true
}

func (e Env) claimAccount() string {
	if l := e.lane(); !l.NoPerson {
		return l.Account
	}
	return sendas.NoPersonLane
}

func (e Env) lane() spool.Lane {
	if e.Spool != nil {
		return e.Spool.Lane()
	}
	return spool.LaneOf(e.Account, e.ServerKey)
}

func (e Env) lost(r *Repo, n int) bool {
	why := e.lane().Lost
	if why == "" {
		return false
	}
	e.CountLost(r, why, n)
	return true
}

func (e Env) inSandbox() bool {
	return e.Spool == nil || !e.Spool.Appendable()
}

func (e Env) lostOutside(r *Repo, n int) bool {
	if e.lane().Lost == sendas.LostUnreadable && e.inSandbox() {
		return false
	}
	return e.lost(r, n)
}

func (e Env) CountLost(r *Repo, why string, n int) {
	if e.Spool != nil && e.Spool.CountLost(why, n) == nil {
		return
	}
	if r != nil && r.GitDir != "" && r.parking().Park(parkedLosses, spool.EncodeLoss(why, n, e.Time())) == nil {
		return
	}
	e.Logf("%d event(s) lost (%s), uncounted", n, why)
}
