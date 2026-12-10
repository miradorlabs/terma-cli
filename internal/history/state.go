package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const Dir = "history"

var ErrUploadRunning = errors.New("another `terma history upload` is already running for this profile")

var ErrYielded = errors.New("the background upload yielded to a foreground upload")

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
	if stateDir == "" {
		return "", errors.New("history state requires a state directory")
	}
	for label, seg := range map[string]string{
		"account":    account,
		"profile":    profile,
		"enrollment": enrollment,
	} {
		if !validPathSegment(seg) {
			return "", fmt.Errorf("invalid history state %s %q", label, seg)
		}
	}
	return filepath.Join(stateDir, Dir, "@"+account, profile, enrollment+".json"), nil
}

func LockUpload(stateDir, account, profile string) (func(), error) {
	if stateDir == "" {
		return nil, errors.New("history lock requires a state directory")
	}
	for label, seg := range map[string]string{"account": account, "profile": profile} {
		if !validPathSegment(seg) {
			return nil, fmt.Errorf("invalid history lock %s %q", label, seg)
		}
	}
	lockPath := filepath.Join(stateDir, Dir, "@"+account, profile, "upload.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, err
	}
	unlock, err := flock.TryLock(lockPath)
	if err != nil {
		if flock.IsBusy(err) {
			return nil, ErrUploadRunning
		}
		return nil, err
	}
	return func() { flock.Remove(lockPath, unlock) }, nil
}

func validPathSegment(seg string) bool {
	return seg != "" &&
		seg == filepath.Base(seg) &&
		!strings.HasPrefix(seg, ".") &&
		!strings.ContainsAny(seg, `/\`)
}

func LoadState(stateDir, account, profile, enrollment, projectID string) (RouteState, bool, error) {
	path, err := StatePath(stateDir, account, profile, enrollment)
	if err != nil {
		return RouteState{}, false, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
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

func SaveState(stateDir string, st RouteState) error {
	path, err := StatePath(stateDir, st.Account, st.Profile, st.Enrollment)
	if err != nil {
		return err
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
	if prev, ok := s.InProgress[k]; ok {
		mod, attempts = prev.SourceModTime, max(0, prev.Attempts)
	} else if wasFailed {
		mod, attempts = frec.SourceModTime, maxInProgressFailures-1
	}
	if mod.IsZero() && len(sourceModTime) > 0 && !sourceModTime[0].IsZero() {
		mod = sourceModTime[0].UTC()
	}
	s.InProgress[k] = SessionRecord{
		SourceSystem:  sourceSystem,
		SessionID:     sessionID,
		UpdatedAt:     at.UTC(),
		SourceModTime: mod,
		Records:       records,
		Bytes:         bytes,
		Attempts:      attempts,
	}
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
	b, err := os.ReadFile(path)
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

func preloadStates(opts Options) (map[string]RouteState, map[string]map[string]bool, map[string]bool, error) {
	existing := map[string]RouteState{}
	byRoute := map[string]map[string]bool{}
	resumable := map[string]bool{}
	for _, t := range opts.State.Projects {
		st, _, err := LoadState(opts.StateDir, opts.Account, opts.Profile, t.EnrollmentID, t.ProjectID)
		if err != nil {
			return nil, nil, nil, err
		}
		existing[t.EnrollmentID] = st
		retry := map[string]FailedRecord{}
		if opts.RetryFailed {
			retry = st.Failed
		}
		if len(st.InProgress)+len(retry) > 0 {
			m := make(map[string]bool, len(st.InProgress)+len(retry))
			for k := range st.InProgress {
				m[k], resumable[k] = true, true
			}
			for k := range retry {
				m[k], resumable[k] = true, true
			}
			byRoute[t.EnrollmentID] = m
		}
	}
	return existing, byRoute, resumable, nil
}

func (o Options) chosenSources() []agents.HistorySource {
	if !o.SourcesChosen {
		return nil
	}
	return append([]agents.HistorySource{}, o.Sources...)
}

func appendAgedOutFailures(projects []routing.Project, only []agents.HistorySource, existing map[string]RouteState, labelFor func(routing.Project) string, sum *Summary) {
	var reads map[string]bool
	if only != nil {
		reads = make(map[string]bool, len(only))
		for _, src := range only {
			reads[src.SourceSystem()] = true
		}
	}
	seen := make(map[string]bool, len(sum.Failed))
	for _, f := range sum.Failed {
		seen[f.EnrollmentID+"\x00"+SessionKey(f.SourceSystem, f.SessionID)] = true
	}
	for _, t := range projects {
		st, ok := existing[t.EnrollmentID]
		if !ok || len(st.Failed) == 0 {
			continue
		}
		keys := make([]string, 0, len(st.Failed))
		for k := range st.Failed {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		label := labelFor(t)
		for _, k := range keys {
			frec := st.Failed[k]
			if seen[t.EnrollmentID+"\x00"+k] || reads != nil && !reads[frec.SourceSystem] {
				continue
			}
			sum.Failed = append(sum.Failed, FailedSession{
				EnrollmentID:    t.EnrollmentID,
				ProjectID:       t.ProjectID,
				ProjectLabel:    label,
				SourceSystem:    frec.SourceSystem,
				SessionID:       frec.SessionID,
				Reason:          frec.Reason,
				RejectedRecords: frec.RejectedRecords,
				Previously:      true,
				FailedAt:        frec.FailedAt,
			})
		}
	}
}
