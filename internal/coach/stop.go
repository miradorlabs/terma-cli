package coach

import (
	"strings"
)

func (s Session) Stop(reply string, active bool) string {
	s.update(func(st *state) {
		if st.TurnCode > 0 && !st.TurnTested && !active && levelFor(s.Level).allows(kindNoTest) && st.nudgeOnce(kindNoTest) {
			st.queue(pending{Kind: kindNoTest}, maxPending)
		}
		lines := TermaLines(reply)
		if reply == "" && st.Replied {
			lines = st.ReplyLines
		}
		st.Replied, st.ReplyLines = false, ""
		if lines != "" {
			st.Hinted = true
		}
	})
	return ""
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

func HasLine(reply string) bool { return TermaLines(reply) != "" }

func isTermaLine(t string) bool {
	return strings.HasPrefix(t, LinePrefix) || strings.HasPrefix(t, legacyLinePrefix)
}

func TermaLines(reply string) string {
	var keep []string
	in := false
	for _, l := range strings.Split(reply, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case isTermaLine(t):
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
