package coach

import (
	"testing"
)

func snapshot(s Session) state {
	var out state
	s.update(func(st *state) { out = *st })
	return out
}

func openWithTranscript(t *testing.T) Session {
	s := open(t, t.TempDir())
	s.ObserveScan(func(int64) (int64, []Call) { return 0, nil })
	return s
}

func scanOf(calls ...Call) func(int64) (int64, []Call) {
	return func(off int64) (int64, []Call) {
		if off > 0 {
			return off, nil
		}
		return 1, calls
	}
}

func TestLateFailureAfterUnknownBatchCallStillCounts(t *testing.T) {
	s := openWithTranscript(t)
	s.Turn("first prompt of the turn")
	var live, failed []Call
	for _, id := range []string{"t1", "t2", "t3"} {
		c := Call{ID: id, Tool: "Edit", Shape: "/repo/a.go", Input: `{"file_path":"/repo/a.go","id":"` + id + `"}`, Edit: true}
		live = append(live, c)
		c.Failed, c.Error = true, "String to replace not found in file."
		failed = append(failed, c)
	}
	s.Tool(prof, nil, live, true)
	s.Tool(prof, scanOf(failed...), nil, true)
	st := snapshot(s)
	if st.Calls != 3 {
		t.Fatalf("calls = %d, want 3", st.Calls)
	}
	if st.TurnEdits != 0 || st.TurnCode != 0 {
		t.Fatalf("failed edits counted as edits: edits=%d code=%d", st.TurnEdits, st.TurnCode)
	}
	if st.KindAt[kindFail] == 0 {
		t.Fatalf("three late failures did not fire the fail nudge: fails=%v", st.Fails)
	}
}

func TestFailureHookThenBatchThenScanCountsOnce(t *testing.T) {
	s := openWithTranscript(t)
	fail := Call{ID: "t1", Tool: "Bash", Shape: "go test", Input: "go test ./a", Failed: true, Error: "exit 1"}
	s.Tool(prof, nil, []Call{fail}, false)
	s.Tool(prof, nil, []Call{{ID: "t1", Tool: "Bash", Shape: "go test", Input: "go test ./a"}}, true)
	s.Tool(prof, scanOf(fail), nil, true)
	st := snapshot(s)
	if st.Calls != 1 || len(st.Fails) != 1 {
		t.Fatalf("calls=%d fails=%v, want one call and one failure", st.Calls, st.Fails)
	}
	for _, n := range st.Fails {
		if n != 1 {
			t.Fatalf("failure counted %d times", n)
		}
	}
}

func TestUnknownBatchCallThenSuccessCountsOnce(t *testing.T) {
	s := openWithTranscript(t)
	s.Turn("first prompt of the turn")
	c := Call{ID: "t1", Tool: "Edit", Shape: "/repo/a.go", Input: "x", Edit: true}
	s.Tool(prof, nil, []Call{c}, true)
	s.Tool(prof, scanOf(c), nil, true)
	s.Observe(c)
	st := snapshot(s)
	if st.Calls != 1 || st.TurnEdits != 1 || st.TurnCode != 1 || len(st.Fails) != 0 {
		t.Fatalf("calls=%d edits=%d code=%d fails=%v", st.Calls, st.TurnEdits, st.TurnCode, st.Fails)
	}
}

func TestObserveSuccessThenFailureSameIDUpgrades(t *testing.T) {
	s := open(t, t.TempDir())
	c := Call{ID: "t1", Tool: "Bash", Shape: "go test", Input: "x"}
	s.Observe(c)
	c.Failed = true
	s.Observe(c)
	s.Observe(c)
	st := snapshot(s)
	if st.Calls != 1 || len(st.Fails) != 1 {
		t.Fatalf("calls=%d fails=%v", st.Calls, st.Fails)
	}
	for _, n := range st.Fails {
		if n != 1 {
			t.Fatalf("failure counted %d times", n)
		}
	}
}
