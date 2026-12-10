package backfillmeta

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
