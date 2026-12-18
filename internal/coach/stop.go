package coach

import (
	"strings"
	"time"
)

type turnNudge struct {
	Kind string `json:"kind"`
	Line bool   `json:"line,omitempty"`
}

type UsageCursor struct {
	UsageAt   int64  `json:"usage_at,omitempty"`
	UsageLast string `json:"usage_last,omitempty"`
	UsageMax  Usage  `json:"usage_max,omitzero"`
}

type UsageScan func(UsageCursor, time.Time) (UsageCursor, Usage)

func (s Session) Stop(reply string, active bool, scan UsageScan) string {
	var out string
	s.update(func(st *state) {
		if scan != nil {
			next, u := scan(st.UsageCursor, st.Since)
			st.UsageCursor = next
			if u.Total() > 0 {
				s.record(Record{Event: EventUsage, Turn: st.Turn, Usage: &u})
				if active && st.Blocked {
					s.record(Record{Event: EventBackstop, BackstopTurn: &u})
				}
			}
		}
		if st.TurnCode > 0 && !st.TurnTested && !active && st.nudgeOnce(kindNoTest) {
			st.queue(pending{Kind: kindNoTest}, maxPending)
		}
		lines := TermaLines(reply)
		if reply == "" && st.Replied {
			reply, lines = "\n", st.ReplyLines
		}
		st.Replied, st.ReplyLines = false, ""
		emitted := EstimateTokens(lines)
		s.credit(lines)
		if len(st.TurnNudges) == 0 {
			if emitted > 0 {
				yes := true
				st.Hinted = true
				s.record(Record{Event: EventOutcome, Kind: kindSelf, Emitted: &yes, EmittedTokens: emitted})
			}
			return
		}
		s.settle(st, lines, emitted)
	})
	return out
}

func (s Session) settle(st *state, lines string, tokens int) {
	if lines != "" {
		st.Hinted = true
	}
	for i, n := range st.TurnNudges {
		emitted := lines != ""
		r := Record{Event: EventOutcome, Kind: n.Kind, Emitted: &emitted}
		if i == 0 {
			r.EmittedTokens = tokens
		}
		s.record(r)
	}
	st.TurnNudges = nil
}

func (s Session) Replied(reply string) {
	lines := TermaLines(reply)
	s.update(func(st *state) {
		st.Replied = true
		if lines != "" {
			st.ReplyLines = strings.TrimSpace(st.ReplyLines + "\n" + lines)
		}
	})
}

func (s Session) credit(lines string) {
	if lines == "" {
		return
	}
	for _, c := range s.load().credits(lines) {
		s.record(Record{Event: EventHabit, Author: c.Author, Habit: c.Habit, EmittedTokens: EstimateTokens(c.Line)})
	}
}

func HasLine(reply string) bool { return TermaLines(reply) != "" }

func TermaLines(reply string) string {
	var keep []string
	in := false
	for _, l := range strings.Split(reply, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, LinePrefix):
			in = true
			keep = append(keep, t)
		case in && strings.HasPrefix(t, ">"):
			keep = append(keep, t)
		default:
			in = false
		}
	}
	return strings.Join(keep, "\n")
}
