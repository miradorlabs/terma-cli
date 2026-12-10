package relay

import "time"

type HistoryBackfillStats struct {
	Profile           string    `json:"profile"`
	State             string    `json:"state"`
	DesiredState      string    `json:"desired_state,omitempty"`
	Generation        uint64    `json:"generation"`
	Running           bool      `json:"running"`
	WorkerPID         int       `json:"worker_pid,omitempty"`
	SessionsDone      int       `json:"sessions_done"`
	SessionsRemaining int       `json:"sessions_remaining"`
	SessionsFailed    int       `json:"sessions_failed"`
	BytesSent         int64     `json:"bytes_sent"`
	WireBytesSent     int64     `json:"wire_bytes_sent"`
	CurrentRateBps    int64     `json:"current_rate_bps"`
	LastError         string    `json:"last_error,omitempty"`
	StartedAt         time.Time `json:"started_at,omitzero"`
	UpdatedAt         time.Time `json:"updated_at,omitzero"`
	NextAttemptAt     time.Time `json:"next_attempt_at,omitzero"`
}
