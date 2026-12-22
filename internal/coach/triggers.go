package coach

import (
	"regexp"
	"slices"
	"strings"
)

const (
	KindCooldown = 5
	maxEditHist  = 3
	settledMark  = "!"
)

func (s Session) observe(st *state, calls []Call) {
	if st.Fails == nil {
		st.Fails = map[string]int{}
	}
	lv := levelFor(s.Level)
	for _, c := range calls {
		tool := toolLabel(c.Tool)
		if tool == "" {
			continue
		}
		if dup, upgrade := st.seen(c); dup {
			if upgrade {
				s.lateOutcome(st, c, tool)
			}
			continue
		}
		if c.NotRun {
			continue
		}
		in := hash("call", tool, c.Input)
		if c.FailHook != "" && st.FailHook != "" && st.Last == in && st.FailHook != c.FailHook {
			st.FailHook = ""
			continue
		}
		st.FailHook = c.FailHook
		st.Calls++
		st.TurnCalls++
		if c.Edit && !c.Failed {
			st.TurnEdits++
			if codeEdit(c) {
				st.TurnCode++
			}
			s.revert(st, c)
		}
		if RunsTests(c.Command) {
			st.TurnTested = true
		}
		if c.Failed {
			s.failure(st, c, tool)
		}
		if in == st.Last {
			st.Repeat++
		} else {
			st.Last, st.Repeat = in, 1
		}
		if st.Repeat >= LoopThreshold && st.KindAt[kindFail] != st.Calls {
			s.trigger(st, pending{Kind: kindLoop, Tool: tool, Count: st.Repeat, Pattern: in})
		}
		if lv.bigTurn && (st.TurnCalls >= lv.bigTurnCalls || st.TurnEdits >= lv.bigTurnEdits) && st.BigTurnAt != st.Turn+1 {
			st.BigTurnAt = st.Turn + 1
			st.queue(pending{Kind: kindBigTurn, Count: st.TurnCalls}, maxPending)
		}
	}
}

func (s Session) failure(st *state, c Call, tool string) {
	f := hash("fail", tool, c.Shape, NormalizeError(c.Error))
	if _, ok := st.Fails[f]; !ok && len(st.Fails) >= maxKeys {
		clear(st.Fails)
	}
	st.Fails[f]++
	if st.Fails[f] >= FailThreshold {
		s.trigger(st, pending{Kind: kindFail, Tool: tool, Count: st.Fails[f], Pattern: f})
	}
}

func (s Session) lateOutcome(st *state, c Call, tool string) {
	if c.Edit {
		st.TurnEdits = max(0, st.TurnEdits-1)
		if codeEdit(c) {
			st.TurnCode = max(0, st.TurnCode-1)
		}
	}
	if !c.NotRun {
		s.failure(st, c, tool)
	}
}

func (s Session) revert(st *state, c Call) {
	if c.Result == "" || c.Shape == "" {
		return
	}
	if st.Edits == nil {
		st.Edits = map[string][]string{}
	}
	key := hash("edit", c.Shape)
	hist, ok := st.Edits[key]
	if !ok && len(st.Edits) >= maxKeys {
		return
	}
	if n := len(hist); n >= 2 && hist[n-2] == c.Result && hist[n-1] != c.Result {
		s.trigger(st, pending{Kind: kindRevert, Count: 2, Pattern: hash("revert", key, c.Result)})
	}
	hist = append(hist, c.Result)
	if len(hist) > maxEditHist {
		hist = hist[len(hist)-maxEditHist:]
	}
	st.Edits[key] = hist
}

func (s Session) trigger(st *state, n pending) {
	if !levelFor(s.Level).allows(n.Kind) {
		return
	}
	key := n.Kind + ":" + n.Pattern
	if st.Nudged[key] {
		return
	}
	if at, ok := st.KindAt[n.Kind]; ok && st.Calls-at < KindCooldown {
		return
	}
	if !st.nudgeOnce(key) {
		return
	}
	if st.KindAt == nil {
		st.KindAt = map[string]int{}
	}
	st.KindAt[n.Kind] = st.Calls
	st.queue(n, maxPending)
}

func (st *state) seen(c Call) (dup, upgrade bool) {
	if c.ID == "" {
		return false, false
	}
	h := hash("id", c.ID)
	mark := h
	if c.Failed || c.NotRun {
		mark = h + settledMark
	}
	if i := slices.IndexFunc(st.Seen, func(v string) bool { return strings.TrimSuffix(v, settledMark) == h }); i >= 0 {
		if mark != h && st.Seen[i] == h {
			st.Seen[i] = mark
			return true, true
		}
		return true, false
	}
	st.Seen = append(st.Seen, mark)
	if len(st.Seen) > maxSeen {
		st.Seen = st.Seen[len(st.Seen)-maxSeen:]
	}
	return false, false
}

func (st *state) nudgeOnce(key string) bool {
	if st.Nudged == nil {
		st.Nudged = map[string]bool{}
	}
	if st.Nudged[key] || len(st.Nudged) >= maxKeys {
		return false
	}
	st.Nudged[key] = true
	return true
}

func (st *state) queue(n pending, limit int) {
	if len(st.Pending) < limit {
		st.Pending = append(st.Pending, n)
	}
}

var testRunners = map[string]bool{
	"pytest": true, "jest": true, "vitest": true, "rspec": true, "phpunit": true, "tox": true, "nox": true, "ctest": true,
}

var testCommands = map[string]bool{
	"go test": true, "make test": true, "make check": true, "npm test": true, "pnpm test": true, "yarn test": true, "bun test": true,
	"cargo test": true, "cargo nextest": true, "dotnet test": true, "mvn test": true, "gradle test": true, "./gradlew test": true,
	"mix test": true, "deno test": true, "npx jest": true, "npx vitest": true,
}

func TestCommand(shape string) bool {
	f := strings.Fields(shape)
	if len(f) == 0 {
		return false
	}
	return testRunners[f[0]] || (len(f) >= 2 && testCommands[f[0]+" "+f[1]])
}

var commandSeparators = regexp.MustCompile(`&&|\|\||[;|\n]`)

func RunsTests(command string) bool {
	for _, seg := range commandSeparators.Split(command, -1) {
		if TestCommand(CommandShape(seg)) {
			return true
		}
	}
	return false
}
