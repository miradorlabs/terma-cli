package coach

import (
	"strings"
	"time"
)

const backstopReason = "Terma: a Terma coach hint this turn asked for a Terma line, and your reply has none. Add only that line now, in the exact form the hint gave (do not repeat your answer). If the coach rules say to skip it here (the person asked to stop coaching, asked for an exact output format, or is rushing), end your turn without adding anything."

type turnNudge struct {
	Kind string `json:"kind"`
	Line bool   `json:"line,omitempty"`
}

func (st *state) wantsLine() bool {
	for _, n := range st.TurnNudges {
		if n.Line {
			return true
		}
	}
	return false
}

type UsageScan func(offset int64, last string, since time.Time) (int64, string, Usage)

func (s Session) Stop(reply string, active bool, scan UsageScan) string {
	var out string
	s.update(func(st *state) {
		if scan != nil {
			next, last, u := scan(st.UsageAt, st.UsageLast, st.Since)
			st.UsageAt, st.UsageLast = next, last
			if u.Total() > 0 {
				s.record(Record{Event: EventUsage, Usage: &u})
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
		switch {
		case emitted > 0 || !st.wantsLine():
			s.settle(st, lines, emitted)
		case !active && !st.Blocked && reply != "":
			st.Blocked = true
			out = backstopReason + s.backstopHabit(st)
			s.record(Record{Event: EventInject, Kind: "backstop", InjectedTokens: EstimateTokens(out)})
		default:
			s.settle(st, "", 0)
		}
	})
	return out
}

func (s Session) backstopHabit(st *state) string {
	d := s.load()
	r, ok := d.habitByKey(st.LastHabit)
	if !ok {
		if r, ok = d.nudgeHabit(kindBackstop, st.HabitUsed, st.LastHabit); !ok {
			return ""
		}
		st.useHabit(r)
	}
	return habitLine(r)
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
