package coach

import (
	"slices"
	"strings"
)

const TranscriptEnd int64 = -1

type activity struct {
	Fails      map[string]int      `json:"fails,omitempty"`
	Last       string              `json:"last,omitempty"`
	FailHook   string              `json:"failure_hook,omitempty"`
	Repeat     int                 `json:"repeat,omitempty"`
	Prompts    []string            `json:"prompts,omitempty"`
	TurnCalls  int                 `json:"turn_calls,omitempty"`
	TurnEdits  int                 `json:"turn_edits,omitempty"`
	TurnCode   int                 `json:"turn_code,omitempty"`
	TurnTested bool                `json:"turn_tested,omitempty"`
	Calls      int                 `json:"calls,omitempty"`
	KindAt     map[string]int      `json:"kind_at,omitempty"`
	Edits      map[string][]string `json:"edits,omitempty"`
	Nudged     map[string]bool     `json:"nudged,omitempty"`
	Pending    []pending           `json:"pending,omitempty"`
	Offset     int64               `json:"offset,omitempty"`
}

func (st *state) leaveScope() {
	nudged := map[string]bool{}
	for _, kind := range []string{kindInterrupt, kindNoTest} {
		if st.Nudged[kind] && !slices.ContainsFunc(st.Pending, func(n pending) bool { return n.Kind == kind }) {
			nudged[kind] = true
		}
	}
	st.activity = activity{Offset: TranscriptEnd, Nudged: nudged}
	for i, v := range st.Seen {
		st.Seen[i] = strings.TrimSuffix(v, settledMark) + settledMark
	}
}
