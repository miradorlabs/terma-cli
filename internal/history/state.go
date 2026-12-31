package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

const Dir = backfillmeta.Dir

var ErrUploadRunning = errors.New("another `terma history upload` is already running for this profile")

var ErrYielded = errors.New("the background upload yielded to a foreground upload")

var ErrSetupLost = errors.New("history upload stopped because setup is no longer valid")

const stateSchemaVersion = 1

type RouteState struct {
	Version    int                      `json:"version"`
	Account    string                   `json:"account"`
	Profile    string                   `json:"profile"`
	Enrollment string                   `json:"enrollment"`
	ProjectID  string                   `json:"project_id"`
	InProgress map[string]SessionRecord `json:"in_progress,omitempty"`
	Done       map[string]SessionRecord `json:"done,omitempty"`
	Failed     map[string]FailedRecord  `json:"failed,omitempty"`
}

type SessionRecord struct {
	SourceSystem  string           `json:"source_system"`
	SessionID     string           `json:"session_id"`
	UpdatedAt     time.Time        `json:"updated_at"`
	SourceModTime time.Time        `json:"source_mod_time,omitempty"`
	Records       int              `json:"records,omitempty"`
	Bytes         int64            `json:"bytes,omitempty"`
	StreamOffsets map[string]int64 `json:"stream_offsets,omitempty"`
	Attempts      int              `json:"attempts,omitempty"`

	LastStrikeAt     time.Time `json:"last_strike_at,omitzero"`
	AckedChunks      int       `json:"acked_chunks,omitempty"`
	AckedChainHash   string    `json:"acked_chain_hash,omitempty"`
	ChunkTargetBytes int       `json:"chunk_target_bytes,omitempty"`
	StampVersion     string    `json:"stamp_version,omitempty"`
}

type FailedRecord struct {
	SourceSystem    string    `json:"source_system"`
	SessionID       string    `json:"session_id"`
	FailedAt        time.Time `json:"failed_at"`
	Reason          string    `json:"reason"`
	RejectedRecords int64     `json:"rejected_records,omitempty"`
	SourceModTime   time.Time `json:"source_mod_time,omitempty"`
}

func SessionKey(sourceSystem, sessionID string) string {
	return sourceSystem + ":" + sessionID
}

func NewRouteState(account, profile, enrollment, projectID string) RouteState {
	return RouteState{
		Version:    stateSchemaVersion,
		Account:    account,
		Profile:    profile,
		Enrollment: enrollment,
		ProjectID:  projectID,
		InProgress: map[string]SessionRecord{},
		Done:       map[string]SessionRecord{},
		Failed:     map[string]FailedRecord{},
	}
}

func StatePath(stateDir, account, profile, enrollment string) (string, error) {
	root, err := backfillmeta.ProfileDir(stateDir, account, profile, "history state")
	if err != nil {
		return "", err
	}
	if !backfillmeta.ValidSegment(enrollment) {
		return "", fmt.Errorf("invalid history state enrollment %q", enrollment)
	}
	return filepath.Join(root, enrollment+".json"), nil
}

func LockUpload(stateDir, account, profile string) (func(), error) {
	root, err := backfillmeta.ProfileDir(stateDir, account, profile, "history lock")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	unlock, err := flock.TryLock(filepath.Join(root, backfillmeta.LockFile))
	if err != nil {
		if flock.IsBusy(err) {
			return nil, ErrUploadRunning
		}
		return nil, err
	}
	return unlock, nil
}

func LoadState(stateDir, account, profile, enrollment, projectID string) (RouteState, bool, error) {
	path, err := StatePath(stateDir, account, profile, enrollment)
	if err != nil {
		return RouteState{}, false, err
	}
	dbPath, err := DBPath(stateDir, account, profile)
	if err != nil {
		return RouteState{}, false, err
	}
	if dbExists(dbPath) {
		return loadStateFromLedger(dbPath, account, profile, enrollment, projectID)
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if dbExists(dbPath) {
			return loadStateFromLedger(dbPath, account, profile, enrollment, projectID)
		}
		return NewRouteState(account, profile, enrollment, projectID), false, nil
	}
	if err != nil {
		return RouteState{}, false, err
	}
	var st RouteState
	if err := json.Unmarshal(b, &st); err != nil {
		return RouteState{}, false, fmt.Errorf("parse history state %s: %w", path, err)
	}
	if st.Account != account || st.Profile != profile || st.Enrollment != enrollment {
		return RouteState{}, false, fmt.Errorf("history state %s identity mismatch", path)
	}
	if st.InProgress == nil {
		st.InProgress = map[string]SessionRecord{}
	}
	if st.Done == nil {
		st.Done = map[string]SessionRecord{}
	}
	if st.Failed == nil {
		st.Failed = map[string]FailedRecord{}
	}
	if st.ProjectID == "" {
		st.ProjectID = projectID
	}
	return st, true, nil
}

func loadStateFromLedger(dbPath, account, profile, enrollment, projectID string) (RouteState, bool, error) {
	var (
		st    RouteState
		found bool
	)
	ctx := context.Background()
	err := readLedger(ctx, dbPath, func(tx *sql.Tx) error {
		if err := checkMeta(ctx, tx, account, profile); err != nil {
			return err
		}
		var err error
		st, found, err = loadRouteState(ctx, tx, account, profile, enrollment, projectID)
		return err
	})
	if err != nil {
		return RouteState{}, false, fmt.Errorf("read history ledger %s: %w", dbPath, err)
	}
	return st, found, nil
}

func SaveState(stateDir string, st RouteState) error {
	path, err := StatePath(stateDir, st.Account, st.Profile, st.Enrollment)
	if err != nil {
		return err
	}
	dbPath, err := DBPath(stateDir, st.Account, st.Profile)
	if err != nil {
		return err
	}
	if dbExists(dbPath) {
		store, err := openStore(dbPath, st.Account, st.Profile)
		if err != nil {
			return err
		}
		werr := store.ReplaceRouteState(st)
		if cerr := store.Close(); werr == nil {
			werr = cerr
		}
		return werr
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	st.Version = stateSchemaVersion
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return config.WriteFileAtomic(path, b, 0o600)
}

func (s *RouteState) MarkInProgress(sourceSystem, sessionID string, at time.Time, records int, bytes int64, sourceModTime ...time.Time) {
	if s.InProgress == nil {
		s.InProgress = map[string]SessionRecord{}
	}
	k := SessionKey(sourceSystem, sessionID)
	frec, wasFailed := s.Failed[k]
	delete(s.Failed, k)
	var mod time.Time
	attempts := 0
	prev, resumed := s.InProgress[k]
	if resumed {
		mod, attempts = prev.SourceModTime, max(0, prev.Attempts)
	} else if wasFailed {
		mod, attempts = frec.SourceModTime, maxInProgressFailures-1
	}
	if mod.IsZero() && len(sourceModTime) > 0 && !sourceModTime[0].IsZero() {
		mod = sourceModTime[0].UTC()
	}
	rec := SessionRecord{
		SourceSystem:  sourceSystem,
		SessionID:     sessionID,
		UpdatedAt:     at.UTC(),
		SourceModTime: mod,
		Records:       records,
		Bytes:         bytes,
		Attempts:      attempts,
	}
	if resumed {
		rec.LastStrikeAt = prev.LastStrikeAt
		rec.AckedChunks, rec.AckedChainHash = prev.AckedChunks, prev.AckedChainHash
		rec.ChunkTargetBytes, rec.StampVersion = prev.ChunkTargetBytes, prev.StampVersion
	}
	s.InProgress[k] = rec
}

func (s *RouteState) MarkDone(sourceSystem, sessionID string, at time.Time, records int, bytes int64) {
	if s.Done == nil {
		s.Done = map[string]SessionRecord{}
	}
	k := SessionKey(sourceSystem, sessionID)
	delete(s.InProgress, k)
	delete(s.Failed, k)
	s.Done[k] = SessionRecord{
		SourceSystem: sourceSystem,
		SessionID:    sessionID,
		UpdatedAt:    at.UTC(),
		Records:      records,
		Bytes:        bytes,
	}
}

func (s *RouteState) SetStreamOffsets(sourceSystem, sessionID string, offsets map[string]int64) {
	k := SessionKey(sourceSystem, sessionID)
	if rec, ok := s.Done[k]; ok && len(offsets) > 0 {
		rec.StreamOffsets = offsets
		s.Done[k] = rec
	}
}

func maxOffsets(dst, src map[string]int64) map[string]int64 {
	for stream, off := range src {
		if off <= 0 {
			continue
		}
		if dst == nil {
			dst = map[string]int64{}
		}
		dst[stream] = max(dst[stream], off)
	}
	return dst
}

func DoneBoundary(stateDir, account, profile, enrollment, source, sessionID string) (map[string]int64, bool) {
	path, err := StatePath(stateDir, account, profile, enrollment)
	if err != nil {
		return nil, false
	}
	dbPath, err := DBPath(stateDir, account, profile)
	if err != nil {
		return nil, false
	}
	if dbExists(dbPath) {
		return doneBoundaryFromLedger(dbPath, account, profile, enrollment, SessionKey(source, sessionID))
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && dbExists(dbPath) {
		return doneBoundaryFromLedger(dbPath, account, profile, enrollment, SessionKey(source, sessionID))
	}
	if err != nil {
		return nil, false
	}
	var st RouteState
	if json.Unmarshal(b, &st) != nil || st.Account != account || st.Profile != profile || st.Enrollment != enrollment {
		return nil, false
	}
	rec, ok := st.Done[SessionKey(source, sessionID)]
	if !ok || len(rec.StreamOffsets) == 0 {
		return nil, false
	}
	return rec.StreamOffsets, true
}

func doneBoundaryFromLedger(dbPath, account, profile, enrollment, key string) (map[string]int64, bool) {
	var (
		offsets map[string]int64
		ok      bool
	)
	ctx := context.Background()
	err := readLedger(ctx, dbPath, func(tx *sql.Tx) error {
		var err error
		offsets, ok, err = doneOffsets(ctx, tx, account, profile, enrollment, key)
		return err
	})
	if err != nil || !ok {
		return nil, false
	}
	return offsets, true
}

func (s *RouteState) MarkFailed(sourceSystem, sessionID string, at time.Time, reason string, rejected int64) {
	if s.Failed == nil {
		s.Failed = map[string]FailedRecord{}
	}
	k := SessionKey(sourceSystem, sessionID)
	mod := s.resumeModTime(k)
	delete(s.InProgress, k)
	s.Failed[k] = FailedRecord{
		SourceSystem:    sourceSystem,
		SessionID:       sessionID,
		FailedAt:        at.UTC(),
		Reason:          reason,
		RejectedRecords: rejected,
		SourceModTime:   mod,
	}
}

func (s *RouteState) failedInARow(since time.Time) int {
	if since.IsZero() {
		return 0
	}
	for _, rec := range s.Done {
		if rec.UpdatedAt.After(since) {
			since = rec.UpdatedAt
		}
	}
	n := 0
	for _, f := range s.Failed {
		if !f.FailedAt.Before(since) && (f.RejectedRecords > 0 || strings.HasPrefix(f.Reason, "HTTP 4")) {
			n++
		}
	}
	return n
}

func (s *RouteState) resumeModTime(key string) time.Time {
	if rec, ok := s.InProgress[key]; ok && !rec.SourceModTime.IsZero() {
		return rec.SourceModTime
	}
	return s.Failed[key].SourceModTime
}

func (s *RouteState) IsDone(key string) bool {
	_, ok := s.Done[key]
	return ok
}

func (s *RouteState) IsFailed(key string) (FailedRecord, bool) {
	rec, ok := s.Failed[key]
	return rec, ok
}

func (s *RouteState) IsInProgress(key string) bool {
	_, ok := s.InProgress[key]
	return ok
}
