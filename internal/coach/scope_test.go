package coach

import (
	"slices"
	"strconv"
	"testing"
)

func TestALaterRepositoryNeverSeesEarlierActivity(t *testing.T) {
	edit := Call{Tool: "Edit", Shape: "/r/a.go", Edit: true}
	write := func(result string) Call {
		return Call{Tool: "Write", Shape: "/r/a.go", Input: result, Edit: true, Result: result}
	}
	call := func(id string, failed bool) Call {
		return Call{ID: id, Tool: "Bash", Shape: "make", Input: id, Failed: failed, Error: "boom"}
	}
	const prompt = "fix the upload client"
	for _, tc := range []struct {
		name          string
		kind          string
		before, after func(Session)
	}{
		{"a queued nudge", kindNoTest, func(s Session) { s.Observe(edit); s.Stop("", false) }, func(Session) {}},
		{"an untested edit", kindNoTest, func(s Session) { s.Observe(edit) }, func(s Session) { s.Stop("", false) }},
		{"a repeated prompt", kindPrompt, func(s Session) { s.Turn(prompt) }, func(s Session) { s.Turn(prompt) }},
		{"a reverted edit", kindRevert, func(s Session) { s.Observe(write("one"), write("two")) }, func(s Session) { s.Observe(write("one")) }},
		{"a loop", kindLoop, func(s Session) { s.Observe(call("", false), call("", false)) }, func(s Session) { s.Observe(call("", false)) }},
		{"failures", kindFail, func(s Session) { s.Observe(call("1", true), call("2", true)) }, func(s Session) { s.Observe(call("3", true)) }},
		{"late failures", kindFail, func(s Session) { s.Observe(call("1", false), call("2", false)) },
			func(s Session) { s.Observe(call("1", true), call("2", true), call("3", true)) }},
	} {
		for scope, want := range map[string]bool{"repo-a": true, "repo-b": false} {
			t.Run(tc.name+" in "+scope, func(t *testing.T) {
				s := open(t, t.TempDir())
				s.Scope = "repo-a"
				s.Start(prof)
				s.Turn("start here please")
				tc.before(s)
				s.Scope = scope
				tc.after(s)
				s.Take(prof)
				if got := slices.ContainsFunc(s.Nudges(), func(n Nudge) bool { return n.Kind == tc.kind }); got != want {
					t.Fatalf("%s nudge = %v, want %v: %+v", tc.kind, got, want, s.Nudges())
				}
			})
		}
	}
}

func TestMovingRepositoryKeepsTheConversation(t *testing.T) {
	s := open(t, t.TempDir())
	s.Scope = "repo-a"
	s.Start(prof)
	s.Turn("start here please")
	s.Replied("> **:: Terma tip:** ask for a plan first.")
	before := snapshot(s)
	s.Scope = "repo-b"
	if out := s.Take(prof); out != "" {
		t.Fatalf("the move sent %q", out)
	}
	after := snapshot(s)
	if !before.Hinted || !after.Hinted || after.Turn != before.Turn || after.Guide != before.Guide {
		t.Fatalf("before %+v, after %+v", before, after)
	}
}

func TestAOnceOnlyNudgeIsDeliveredOnceAcrossRepositories(t *testing.T) {
	s := open(t, t.TempDir())
	s.Start(prof)
	untested, interrupts := 0, 0
	for i := range 4 {
		s.Scope = "repo-" + strconv.Itoa(i%2)
		s.Turn("task number " + strconv.Itoa(i))
		s.Observe(Call{Tool: "Edit", Shape: "/r/a.go", Input: strconv.Itoa(i), Edit: true})
		s.Stop("", false)
		s.Interrupted()
		if i > 0 {
			s.Take(prof)
		}
		for _, n := range s.Nudges() {
			switch n.Kind {
			case kindNoTest:
				untested++
			case kindInterrupt:
				interrupts++
			}
		}
	}
	if untested != 1 || interrupts != 1 {
		t.Fatalf("untested-change nudge sent %d times, interrupt nudge %d times", untested, interrupts)
	}
}

func TestACallThatDidNotRunCountsForNothing(t *testing.T) {
	denied := func(id string) Call {
		return Call{ID: id, Tool: "Bash", Shape: "go test", Input: "x", Command: "go test ./...", Failed: true, NotRun: true, Error: "denied"}
	}
	s := open(t, t.TempDir())
	s.Turn("start here please")
	s.Observe(Call{ID: "e", Tool: "Edit", Shape: "/r/a.go", Edit: true}, denied("1"), denied("2"), denied("3"))
	failed := denied("1")
	failed.NotRun = false
	s.Observe(failed)
	st := snapshot(s)
	if st.Calls != 1 || st.TurnTested || len(st.Fails) != 0 || st.Repeat != 1 {
		t.Fatalf("calls=%d tested=%v fails=%v repeat=%d", st.Calls, st.TurnTested, st.Fails, st.Repeat)
	}
	s.Observe(Call{ID: "e", Tool: "Edit", Shape: "/r/a.go", Edit: true, Failed: true, NotRun: true})
	if st = snapshot(s); st.TurnEdits != 0 || st.TurnCode != 0 || len(st.Fails) != 0 {
		t.Fatalf("an edit later reported as denied: edits=%d code=%d fails=%v", st.TurnEdits, st.TurnCode, st.Fails)
	}
}

func TestABatchCallDeniedInTheTranscriptIsNotAnEdit(t *testing.T) {
	s := open(t, t.TempDir())
	s.Turn("start here please")
	c := Call{ID: "e", Tool: "Edit", Shape: "/r/a.go", Input: "x", Edit: true}
	refused := c
	refused.Failed, refused.NotRun = true, true
	s.Tool(prof, scanOf(refused), []Call{c}, true)
	if st := snapshot(s); st.Calls != 0 || st.TurnEdits != 0 {
		t.Fatalf("calls=%d edits=%d", st.Calls, st.TurnEdits)
	}
}
