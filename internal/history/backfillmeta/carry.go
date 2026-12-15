package backfillmeta

import (
	"strings"
	"time"
)

const DroppedWarning = "Some records were too large to upload."

func (st Status) HasDropsSince(first uint64) bool {
	return first > 0 && st.Generation >= first && strings.HasPrefix(st.LastError, DroppedWarning)
}

func (j Job) Status(st Status) (Status, bool) {
	if st.Generation == j.Generation {
		return st, true
	}
	out := Status{Generation: j.Generation}
	if j.FirstGeneration == 0 || st.Generation < j.FirstGeneration || st.Generation > j.Generation || st.State == StateComplete || st.State == StateCompleteWithIssues {
		return out, false
	}
	out.StartedAt = st.StartedAt
	out.SessionsDone, out.SessionsRemaining, out.SessionsFailed = st.SessionsDone, st.SessionsRemaining, st.SessionsFailed
	out.BytesSent, out.WireBytesSent = st.BytesSent, st.WireBytesSent
	if st.HasDropsSince(j.FirstGeneration) {
		out.LastError = DroppedWarning
	}
	return out, false
}

func (j Job) DisplayStatus(prev Status, pid int, now time.Time) Status {
	st, _ := j.Status(prev)
	st.WorkerPID = pid
	if pid == 0 {
		st.CurrentRateBps = 0
	}
	switch j.DesiredState {
	case DesiredPaused:
		st.State = StatePaused
	case DesiredRunning:
		switch {
		case j.WaitState == StatePausedAuth:
			st.State, st.LastError = StatePausedAuth, "check this profile's sign-in with `terma setup`"
		case j.NextAttemptAt.After(now):
			st.State = j.WaitState
		case pid != 0:
			if !Waiting(st.State) {
				st.State = StateRunning
			}
		case st.State != StateRetryBackoff && st.State != StateYielded && st.State != StatePausedAuth:
			st.State = StateQueued
		}
	default:
		if st.State != StateComplete && st.State != StateCompleteWithIssues {
			st.State = StateIdle
		}
	}
	return st
}

func Waiting(state string) bool {
	return state == StateOffline || state == StateThrottled
}
