package history

import (
	"slices"
	"time"
)

const (
	SkipActive               = "active"
	SkipOutsideSince         = "outside_since"
	SkipAlreadyDone          = "already_done"
	SkipAlreadyHeld          = "already_held"
	SkipFailedPreviously     = "failed_previously"
	SkipHoldingsFailed       = "holdings_check_failed"
	SkipOrgAccessLost        = "org_access_lost"
	SkipSendFailed           = "send_failed"
	SkipDeselected           = "deselected"
	SkipPolicyChanged        = "policy_changed"
	SkipNoCwd                = "no_cwd"
	SkipMissingCwd           = "missing_cwd"
	SkipOriginMismatch       = "origin_mismatch"
	SkipMissingFile          = "missing_file"
	SkipUnreadable           = "unreadable"
	SkipUnroutable           = "unroutable"
	SkipNotCollected         = "not_collected"
	SkipNotSelected          = "not_selected"
	SkipWrongEnvironment     = "wrong_environment"
	SkipEmptyAfterFilter     = "empty_after_filter"
	SkipRecordTooLarge       = "record_too_large"
	SkipProjectBlockedPrefix = "project_blocked:"
)

const DefaultActiveWindow = time.Hour

type ProgressKind string

const (
	ProgressStart          ProgressKind = "start"
	ProgressDiscover       ProgressKind = "discover"
	ProgressHoldings       ProgressKind = "holdings"
	ProgressPlan           ProgressKind = "plan"
	ProgressSessionStart   ProgressKind = "session_start"
	ProgressSessionDone    ProgressKind = "session_done"
	ProgressSessionFailed  ProgressKind = "session_failed"
	ProgressSessionSkipped ProgressKind = "session_skipped"
	ProgressRouteBlocked   ProgressKind = "route_blocked"
	ProgressRetryWait      ProgressKind = "retry_wait"
)

const (
	BlockPhaseDiscovery = "discovery"
	BlockPhasePlan      = "plan"
	BlockPhaseUpload    = "upload"
)

type ProgressEvent struct {
	Kind         ProgressKind
	RouteLabel   string
	EnrollmentID string
	ProjectID    string
	SourceSystem string
	SessionID    string
	Index        int
	Total        int
	Overall      int
	OverallTotal int
	Records      int
	Bytes        int64
	SourceBytes  int64
	Reason       string
	SkipReason   string
	Phase        string
	Skipped      int
	Skips        map[string]int
	Plan         *UploadPlan
	RetryWait    *RetryWaitEvent
}

type UploadPlan struct {
	HoldingsChecked bool           `json:"holdings_checked"`
	Sessions        int            `json:"sessions"`
	ResumeSessions  int            `json:"resume_sessions"`
	Records         int            `json:"records"`
	SourceBytes     int64          `json:"source_bytes"`
	EstimatedBytes  int64          `json:"estimated_bytes,omitempty"`
	SkippedSessions map[string]int `json:"skipped_sessions"`
	Projects        []PlanProject  `json:"projects"`
}

type PlanProject struct {
	EnrollmentID    string         `json:"enrollment_id"`
	ProjectID       string         `json:"project_id"`
	ProjectLabel    string         `json:"project_label"`
	Sessions        int            `json:"sessions"`
	ResumeSessions  int            `json:"resume_sessions"`
	Records         int            `json:"records"`
	SourceBytes     int64          `json:"source_bytes"`
	EstimatedBytes  int64          `json:"estimated_bytes,omitempty"`
	SkippedSessions map[string]int `json:"skipped_sessions"`
}

func sessionEvent(kind ProgressKind, b *routeBucket, sp *routeSessionPlan, skipReason string) ProgressEvent {
	return ProgressEvent{
		Kind:         kind,
		RouteLabel:   b.label,
		EnrollmentID: b.project.EnrollmentID,
		ProjectID:    b.project.ProjectID,
		SourceSystem: sp.file.SourceSystem,
		SessionID:    sp.file.SessionID,
		Overall:      sp.overall,
		SourceBytes:  sp.sourceBytes,
		SkipReason:   skipReason,
	}
}

type RoutePlan struct {
	EnrollmentID   string `json:"enrollment_id"`
	ProjectID      string `json:"project_id"`
	ProjectLabel   string `json:"project_label"`
	Sessions       int    `json:"sessions"`
	ResumeSessions int    `json:"resume_sessions,omitempty"`
	Records        int    `json:"records"`
	EstimatedBytes int64  `json:"estimated_bytes"`
}

type FailedSession struct {
	EnrollmentID    string    `json:"enrollment_id"`
	ProjectID       string    `json:"project_id"`
	ProjectLabel    string    `json:"project_label"`
	SourceSystem    string    `json:"source_system"`
	SessionID       string    `json:"session_id"`
	Reason          string    `json:"reason"`
	RejectedRecords int64     `json:"rejected_records,omitempty"`
	Previously      bool      `json:"previously,omitempty"`
	FailedAt        time.Time `json:"failed_at"`
}

type ProjectIssue struct {
	EnrollmentID string `json:"enrollment_id"`
	ProjectID    string `json:"project_id"`
	ProjectLabel string `json:"project_label"`
	Skipped      int    `json:"skipped"`
	Reason       string `json:"reason"`
	Retryable    bool   `json:"-"`

	RefusedAt time.Time `json:"-"`
}

type Summary struct {
	DryRun          bool            `json:"dry_run,omitempty"`
	Interrupted     bool            `json:"interrupted,omitempty"`
	DiscoveredFiles int             `json:"discovered_files"`
	SentSessions    int             `json:"sent_sessions"`
	SentRecords     int             `json:"sent_records"`
	SentBytes       int64           `json:"sent_bytes"`
	Planned         []RoutePlan     `json:"planned,omitempty"`
	SkippedSessions map[string]int  `json:"skipped_sessions,omitempty"`
	SkippedSegments map[string]int  `json:"skipped_segments,omitempty"`
	Failed          []FailedSession `json:"failed,omitempty"`
	ProjectIssues   []ProjectIssue  `json:"project_issues,omitempty"`
	Unreadable      []string        `json:"unreadable,omitempty"`

	FinishPendingSince        time.Time      `json:"-"`
	UnreadableRoots           int            `json:"-"`
	RetryableDiscoveryBlocked int            `json:"-"`
	Accepted                  []string       `json:"-"`
	DeferredItems             []DeferredItem `json:"-"`
}

type DeferredItem struct {
	Kind         string
	SourceSystem string
	ID           string
}

func newSummary(dryRun bool) Summary {
	return Summary{
		DryRun:          dryRun,
		SkippedSessions: map[string]int{},
		SkippedSegments: map[string]int{},
	}
}

func (s *Summary) addSkippedSession(reason string, n int) {
	if n <= 0 {
		return
	}
	if s.SkippedSessions == nil {
		s.SkippedSessions = map[string]int{}
	}
	s.SkippedSessions[reason] += n
}

func (s *Summary) addSkippedSegment(reason string, n int) {
	if n <= 0 {
		return
	}
	if s.SkippedSegments == nil {
		s.SkippedSegments = map[string]int{}
	}
	s.SkippedSegments[reason] += n
}

const maxUnreadablePaths = 3

func (s *Summary) addUnreadable(path string) {
	if path == "" || len(s.Unreadable) >= maxUnreadablePaths || slices.Contains(s.Unreadable, path) {
		return
	}
	s.Unreadable = append(s.Unreadable, path)
}

func SortedSkipKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k, v := range m {
		if v > 0 {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

func (s *Summary) accept(enrollment string) {
	if !slices.Contains(s.Accepted, enrollment) {
		s.Accepted = append(s.Accepted, enrollment)
	}
}
