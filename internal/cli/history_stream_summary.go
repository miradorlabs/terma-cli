package cli

import (
	"context"
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/history"
)

const (
	maxSummaryLineBytes = 2 << 20
	maxTrimmedReason    = 200
)

type historyStreamSummary struct {
	Type            string          `json:"type"`
	Summary         history.Summary `json:"summary"`
	FailedTruncated int             `json:"failed_truncated,omitempty"`
}

func (s *historyStream) summary(sum history.Summary) {
	s.finalWritten = s.write(budgetStreamSummary(historyStreamSummary{Type: historyLineSummary, Summary: sum}, maxSummaryLineBytes), true)
}

func summaryLineSize(line historyStreamSummary) int {
	b, err := encodeStreamLine(line)
	if err != nil {
		return 0
	}
	return len(b)
}

func jsonSize(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b) + 1
}

func budgetStreamSummary(line historyStreamSummary, budget int) historyStreamSummary {
	size := summaryLineSize(line)
	if size <= budget {
		return line
	}
	sum := &line.Summary
	sum.Failed = slices.Clone(sum.Failed)
	sum.ProjectIssues = slices.Clone(sum.ProjectIssues)
	sum.Planned = slices.Clone(sum.Planned)
	steps := []func(excess int){
		func(excess int) { line.FailedTruncated += dropOldestFailures(sum, excess, true) },
		func(int) {
			for i := range sum.Failed {
				sum.Failed[i].Reason = shortenReason(sum.Failed[i].Reason)
			}
		},
		func(excess int) { line.FailedTruncated += dropOldestFailures(sum, excess, false) },
		func(int) {
			for i := range sum.ProjectIssues {
				sum.ProjectIssues[i].Reason = shortenReason(sum.ProjectIssues[i].Reason)
			}
		},
		func(excess int) { sum.ProjectIssues = dropTail(sum.ProjectIssues, excess) },
		func(excess int) { sum.Planned = dropTail(sum.Planned, excess) },
		func(int) {
			line.FailedTruncated += len(sum.Failed)
			sum.Failed, sum.ProjectIssues, sum.Planned, sum.Unreadable = nil, nil, nil, nil
		},
	}
	for _, step := range steps {
		step(size - budget)
		if size = summaryLineSize(line); size <= budget {
			break
		}
	}
	return line
}

func shortenReason(r string) string {
	if len(r) <= maxTrimmedReason {
		return r
	}
	cut := maxTrimmedReason - len("…")
	for cut > 0 && !utf8.RuneStart(r[cut]) {
		cut--
	}
	return r[:cut] + "…"
}

func dropOldestFailures(sum *history.Summary, excess int, previously bool) int {
	idx := make([]int, 0, len(sum.Failed))
	for i, f := range sum.Failed {
		if f.Previously == previously {
			idx = append(idx, i)
		}
	}
	slices.SortStableFunc(idx, func(a, b int) int {
		return sum.Failed[a].FailedAt.Compare(sum.Failed[b].FailedAt)
	})
	drop := map[int]bool{}
	freed := 0
	for _, i := range idx {
		if freed >= excess {
			break
		}
		drop[i] = true
		freed += jsonSize(sum.Failed[i])
	}
	if len(drop) == 0 {
		return 0
	}
	kept := sum.Failed[:0]
	for i, f := range sum.Failed {
		if !drop[i] {
			kept = append(kept, f)
		}
	}
	sum.Failed = kept
	return len(drop)
}

func dropTail[T any](items []T, excess int) []T {
	freed := 0
	n := len(items)
	for n > 0 && freed < excess {
		n--
		freed += jsonSize(items[n])
	}
	return items[:n]
}

type streamHeartbeat struct {
	keepalive *history.Keepalive
	halt      func()
}

func (h *streamHeartbeat) begin(ctx context.Context) {
	if h == nil || h.keepalive == nil || h.halt != nil {
		return
	}
	h.halt = h.keepalive.Heartbeat(ctx, history.RetryPhaseDiscover)
}

func (h *streamHeartbeat) stop() {
	if h == nil || h.halt == nil {
		return
	}
	h.halt()
}
