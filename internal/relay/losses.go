package relay

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

const lossesFile = "losses.json"

const lossWindow = maxOutboxAge

const (
	lostSignedOut  = "signed_out"
	lostUnreadable = "unreadable"
)

const lostPolicyTimeout = "policy_timeout"
const lostNoDestination = "no_destination"
const lostUnwritten = "outbox_write_failed"

type OutboxLosses struct {
	Counts map[string]int `json:"counts,omitempty"`
	Last   time.Time      `json:"last,omitzero"`
}

func ReadOutboxLosses(dir string) (OutboxLosses, error) {
	var l OutboxLosses
	data, err := os.ReadFile(filepath.Join(dir, lossesFile))
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	return l, json.Unmarshal(data, &l)
}

type lossGroup struct {
	OutboxLosses
	first time.Time
}

func (g lossGroup) followedBy(next lossGroup) lossGroup {
	if len(next.Counts) == 0 {
		return g
	}
	if len(g.Counts) == 0 || next.first.Sub(g.Last) > lossWindow {
		return next
	}
	counts := maps.Clone(g.Counts)
	for reason, n := range next.Counts {
		counts[reason] += n
	}
	if next.Last.After(g.Last) {
		g.Last = next.Last
	}
	if next.first.Before(g.first) {
		g.first = next.first
	}
	g.Counts = counts
	return g
}

func lossesAt(lost map[string]int, at time.Time) lossGroup {
	counts := maps.Clone(lost)
	maps.DeleteFunc(counts, func(_ string, n int) bool { return n == 0 })
	return lossGroup{OutboxLosses: OutboxLosses{Counts: counts, Last: at.UTC()}, first: at.UTC()}
}

func (r *Relay) noteLosses(lost map[string]int, at time.Time) {
	r.lossMu.Lock()
	defer r.lossMu.Unlock()
	r.unwritten = r.unwritten.followedBy(lossesAt(lost, at))
}

func (r *Relay) flushLosses() {
	if r.outbox.dir == "" {
		return
	}
	r.lossFileMu.Lock()
	defer r.lossFileMu.Unlock()
	r.lossMu.Lock()
	group := r.unwritten
	r.unwritten = lossGroup{}
	r.lossMu.Unlock()
	if len(group.Counts) == 0 {
		return
	}
	saved, err := ReadOutboxLosses(r.outbox.dir)
	if _, unread := errors.AsType[*fs.PathError](err); !unread {
		err = writeLosses(r.outbox.dir, saved, group)
	}
	if err != nil {
		r.lossMu.Lock()
		r.unwritten = group.followedBy(r.unwritten)
		r.lossMu.Unlock()
	}
}

func (r *Relay) recordLosses(lost map[string]int, now time.Time) {
	r.noteLosses(lost, now)
	r.flushLosses()
}

func writeLosses(dir string, saved OutboxLosses, group lossGroup) error {
	return config.WriteJSON(filepath.Join(dir, lossesFile), lossGroup{OutboxLosses: saved}.followedBy(group).OutboxLosses, 0o600)
}
