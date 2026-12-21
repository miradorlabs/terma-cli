package coach

import (
	"encoding/json"
	"testing"
)

func TestCallFromKeepsTheFailureText(t *testing.T) {
	for name, tc := range map[string]struct {
		response string
		want     string
	}{
		"exit code with output": {`{"exit_code":1,"output":"build failed: missing module"}`, "build failed: missing module"},
		"error string":          {`{"error":"permission denied"}`, "permission denied"},
		"stderr":                {`{"exitCode":2,"stdout":"","stderr":"no such file"}`, "no such file"},
		"success has none":      {`{"exit_code":0,"output":"ok"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := CallFrom("Bash", json.RawMessage(`{"command":"go build ./..."}`), json.RawMessage(tc.response), false)
			if c.Error != tc.want {
				t.Fatalf("Error = %q, want %q", c.Error, tc.want)
			}
		})
	}
}

func TestFailuresWithDifferentReasonsDoNotNudgeAsOne(t *testing.T) {
	s := open(t, t.TempDir())
	for i, reason := range []string{"cannot find package foo", "undefined: bar", "syntax error near baz"} {
		r := json.RawMessage(`{"exit_code":1,"output":"` + reason + `"}`)
		c := CallFrom("Bash", json.RawMessage(`{"command":"go build ./`+string(rune('a'+i))+`"}`), r, false)
		s.Observe(c)
	}
	if st := snapshot(s); st.KindAt[kindFail] != 0 {
		t.Fatalf("three different failures fired the same-reason nudge: %v", st.Fails)
	}
}

func TestFailNudgeStillFiresAfterManyDistinctFailures(t *testing.T) {
	s := open(t, t.TempDir())
	s.update(func(st *state) {
		st.Fails = map[string]int{}
		for i := range maxKeys {
			st.Fails[hash("old", string(rune(i)))] = 1
		}
	})
	for _, in := range []string{"go test ./a", "go test ./b", "go test ./c"} {
		s.Observe(Call{Tool: "Bash", Shape: "go test", Input: in, Failed: true, Error: "fresh reason"})
	}
	if st := snapshot(s); st.KindAt[kindFail] == 0 {
		t.Fatalf("a full failure table silenced a new repeated failure (%d keys)", len(st.Fails))
	}
}
