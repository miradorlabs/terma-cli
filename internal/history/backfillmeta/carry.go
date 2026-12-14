package backfillmeta

import "strings"

const DroppedWarning = "Some records were too large to upload."

func (st Status) HasDropsSince(first uint64) bool {
	return first > 0 && st.Generation >= first && strings.HasPrefix(st.LastError, DroppedWarning)
}

func (j Job) Status(st Status) (Status, bool) {
	out, current := ForGeneration(st, j.Generation)
	if !current && st.HasDropsSince(j.FirstGeneration) {
		out.LastError = DroppedWarning
	}
	return out, current
}

func CarriesCounters(prev Status, gen uint64) bool {
	return prev.Generation == gen || prev.State != StateComplete && prev.State != StateCompleteWithIssues
}

func ForGeneration(st Status, gen uint64) (Status, bool) {
	if st.Generation == gen {
		return st, true
	}
	if !CarriesCounters(st, gen) {
		return Status{Generation: gen}, false
	}
	return Status{
		Generation:        gen,
		StartedAt:         st.StartedAt,
		SessionsDone:      st.SessionsDone,
		SessionsRemaining: st.SessionsRemaining,
		SessionsFailed:    st.SessionsFailed,
		BytesSent:         st.BytesSent,
		WireBytesSent:     st.WireBytesSent,
	}, false
}

func Waiting(state string) bool {
	return state == StateOffline || state == StateThrottled
}
