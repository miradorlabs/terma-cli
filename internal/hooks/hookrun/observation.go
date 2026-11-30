package hookrun

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type Observation struct {
	Tool      string
	Source    string
	StateDir  string
	SessionID string
	Hook      string
	TurnID    string
	Attrs     map[string]any
}

type ObservationState struct {
	Stream   string       `json:"stream"`
	Sequence uint64       `json:"sequence"`
	LastHash string       `json:"last_hash"`
	At       time.Time    `json:"at"`
	Pending  *spool.Event `json:"pending,omitempty"`
	LostHash string       `json:"lost_hash,omitempty"`
	LostAt   time.Time    `json:"lost_at,omitzero"`
}

func (e Env) CaptureObservation(ctx context.Context, r *Repo, o Observation) {
	if e.Spool == nil {
		return
	}
	attrs := o.Attrs
	if attrs == nil {
		attrs = map[string]any{}
	}
	attrs[AttrProjectID] = r.ProjectID
	raw, _ := json.Marshal(attrs)
	hash := EvidenceID(string(raw) + r.routeSalt())
	dir := filepath.Join(e.StateDir, o.StateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	path := filepath.Join(dir, EvidenceID(o.SessionID+"\x00"+r.Root)+".json")
	ctx, cancel := context.WithTimeout(ctx, observationLockWait)
	defer cancel()
	var unlock func()
	var err error
	for {
		unlock, err = LockEvidence(path + ".lock")
		if err == nil {
			break
		}
		if !isLockBusy(err) {
			e.Logf("%s capture lock: %v", o.Tool, err)
			return
		}
		select {
		case <-ctx.Done():
			gap := map[string]any{semconv.GenAIMainAgentNameKey: o.Tool, semconv.TermaEvidenceSourceKey: o.Source, semconv.TermaEvidenceStatusKey: "lock_timeout", semconv.TermaHookEventKey: o.Hook}
			if o.TurnID != "" {
				gap[semconv.TermaTurnIDKey] = o.TurnID
			}
			e.EmitFor(r, spool.Event{Name: semconv.TermaSessionCaptureEvent, SessionID: o.SessionID, Attrs: gap})
			return
		case <-time.After(observationLockPoll):
		}
	}
	defer unlock()
	var state ObservationState
	b, err := readCheckpoint(path)
	fresh := os.IsNotExist(err)
	if err != nil && !fresh {
		e.Logf("%s checkpoint read: %v", o.Tool, err)
		return
	}
	if !fresh && (len(b) > 64<<10 || json.Unmarshal(b, &state) != nil || state.Stream == "") {
		state = ObservationState{}
		attrs[semconv.TermaCaptureGapKey] = semconv.TermaCaptureGapInvalidCheckpoint
	}
	if state.Stream == "" {
		state.Stream = rand.Text()
	}
	write := func() error {
		b, err := json.Marshal(state)
		if err != nil {
			return err
		}
		return WriteState(path, b)
	}
	if state.Pending != nil {
		if err = e.Spool.AppendAsCollected(*state.Pending); err != nil {
			e.Logf("%s pending append: %v", o.Tool, err)
			return
		}
		state.Pending = nil
		if err = write(); err != nil {
			e.Logf("%s checkpoint: %v", o.Tool, err)
			return
		}
	}
	if state.LastHash == hash && !e.Time().Before(state.At) && e.Time().Sub(state.At) < QuotaHeartbeat {
		return
	}
	if e.lane().Lost != "" {
		if state.LostHash == hash && !e.Time().Before(state.LostAt) && e.Time().Sub(state.LostAt) < QuotaHeartbeat {
			return
		}
		e.lost(r, 1)
		state.LostHash, state.LostAt = hash, e.Time()
		if err = write(); err != nil {
			e.Logf("%s checkpoint: %v", o.Tool, err)
		}
		return
	}
	state.Sequence++
	state.LastHash, state.At = hash, e.Time()
	state.LostHash, state.LostAt = "", time.Time{}
	attrs[semconv.TermaObservationStreamKey], attrs[semconv.TermaObservationSequenceKey] = state.Stream, state.Sequence
	attrs[semconv.TermaObservationIDKey] = EvidenceID(fmt.Sprintf("%s\x00%s\x00%d", o.Tool, state.Stream, state.Sequence))
	lane := e.lane()
	pending := e.Routed(r, spool.Event{Time: e.Time(), Name: semconv.TermaSessionObservationEvent, SessionID: o.SessionID, Repository: r.Repository, Attrs: attrs, Account: lane.Account, NoPerson: lane.NoPerson})
	state.Pending = &pending
	if err = write(); err != nil {
		e.Logf("%s checkpoint: %v", o.Tool, err)
		return
	}
	if err = e.Spool.AppendAsCollected(*state.Pending); err != nil {
		e.Logf("%s observation append: %v", o.Tool, err)
		return
	}
	state.Pending = nil
	if err = write(); err != nil {
		e.Logf("%s checkpoint: %v", o.Tool, err)
	}
	if fresh {
		PruneState(dir, e.Time().Add(-spool.MaxAge))
	}
}

func readCheckpoint(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("checkpoint is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, (64<<10)+1))
}
