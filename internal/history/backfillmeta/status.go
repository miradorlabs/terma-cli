package backfillmeta

import "time"

const (
	StateIdle               = "idle"
	StateRunning            = "running"
	StateYielded            = "yielded"
	StatePaused             = "paused"
	StatePausedAuth         = "paused_auth"
	StateDeferredRetry      = "deferred_retry"
	StateRetryBackoff       = "retry_backoff"
	StateComplete           = "complete"
	StateCompleteWithIssues = "complete_with_issues"
)

type Status struct {
	Generation          uint64
	State               string
	StartedAt           time.Time
	UpdatedAt           time.Time
	SessionsDone        int
	SessionsRemaining   int
	SessionsFailed      int
	BytesSent           int64
	WireBytesSent       int64
	CurrentRateBps      int64
	LastError           string
	WorkerPID           int
	DeferredFingerprint string
	DeferredPasses      int
}
