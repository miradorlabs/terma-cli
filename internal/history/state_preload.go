package history

import (
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func preloadStates(opts Options, store *Store) (map[string]RouteState, map[string]map[string]bool, map[string]bool, error) {
	existing := map[string]RouteState{}
	byRoute := map[string]map[string]bool{}
	resumable := map[string]bool{}
	for _, t := range opts.State.Projects {
		if opts.blockedLegacy[t.EnrollmentID] != nil {
			continue
		}
		var (
			st  RouteState
			err error
		)
		if store != nil {
			st, _, err = store.LoadRouteState(t.EnrollmentID, t.ProjectID)
		} else {
			st, _, err = LoadState(opts.StateDir, opts.Account, opts.Profile, t.EnrollmentID, t.ProjectID)
		}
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
			for k, f := range retry {
				if opts.retryFailure(f) {
					m[k], resumable[k] = true, true
				}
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
