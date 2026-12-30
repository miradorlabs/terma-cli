package relay

import (
	"encoding/json"
	"errors"
	"io/fs"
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

func (r *Relay) noteLosses(lost map[string]int, at time.Time) {
	r.lossMu.Lock()
	defer r.lossMu.Unlock()
	for reason, n := range lost {
		if n == 0 {
			continue
		}
		if r.unrecorded.Counts == nil {
			r.unrecorded.Counts = map[string]int{}
		}
		r.unrecorded.Counts[reason] += n
		if at.After(r.unrecorded.Last) {
			r.unrecorded.Last = at
		}
	}
}

func (r *Relay) flushLosses() {
	r.lossMu.Lock()
	defer r.lossMu.Unlock()
	if r.outbox.dir != "" && recordLossesDir(r.outbox.dir, r.unrecorded.Counts, r.unrecorded.Last) == nil {
		r.unrecorded = OutboxLosses{}
	}
}

func (r *Relay) recordLosses(lost map[string]int, now time.Time) {
	r.noteLosses(lost, now)
	r.flushLosses()
}

func recordLossesDir(dir string, lost map[string]int, at time.Time) error {
	if len(lost) == 0 {
		return nil
	}
	l, err := ReadOutboxLosses(dir)
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		return err
	}
	if err != nil || l.Counts == nil || at.Sub(l.Last) > lossWindow {
		l = OutboxLosses{Counts: map[string]int{}}
	}
	for reason, n := range lost {
		l.Counts[reason] += n
	}
	if at.After(l.Last) {
		l.Last = at.UTC()
	}
	return config.WriteJSON(filepath.Join(dir, lossesFile), l, 0o600)
}
