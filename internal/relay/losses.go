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

func (r *Relay) recordLosses(lost map[string]int, now time.Time) {
	if r.outbox.dir == "" {
		return
	}
	r.lossMu.Lock()
	defer r.lossMu.Unlock()
	if r.unrecorded == nil {
		r.unrecorded = map[string]int{}
	}
	for reason, n := range lost {
		r.unrecorded[reason] += n
	}
	if recordLossesDir(r.outbox.dir, r.unrecorded, now) == nil {
		clear(r.unrecorded)
	}
}

func recordLossesDir(dir string, lost map[string]int, now time.Time) error {
	var l OutboxLosses
	for reason, n := range lost {
		if n == 0 {
			continue
		}
		if l.Counts == nil {
			if l, _ = ReadOutboxLosses(dir); now.Sub(l.Last) > lossWindow || l.Counts == nil {
				l = OutboxLosses{Counts: map[string]int{}}
			}
		}
		l.Counts[reason] += n
	}
	if l.Counts == nil {
		return nil
	}
	l.Last = now.UTC()
	return config.WriteJSON(filepath.Join(dir, lossesFile), l, 0o600)
}
