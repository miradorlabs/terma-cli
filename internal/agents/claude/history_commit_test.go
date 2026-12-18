package claude

import (
	"fmt"
	"testing"
)

func TestHistoryCommitCandidates(t *testing.T) {
	for _, tc := range []struct {
		name, tool, input, result string
		want                      int
	}{
		{"null", "Bash", `{"command":"git commit","run_in_background":null}`, `{"stdout":"[main 123abcd] Bird"}`, 1},
		{"background", "Bash", `{"command":"git commit","run_in_background":true}`, `{"stdout":"[main 123abcd] Bird"}`, 1},
		{"empty edit", "Edit", `{}`, `{}`, 0},
		{"quiet", "Bash", `{"command":"git commit -qm bird"}`, `{"stdout":""}`, 1},
		{"missing output", "Bash", `{"command":"git commit -qm bird"}`, `null`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			segs := readClaudeHistoryLines(t, "sess", []string{
				fmt.Sprintf(`{"type":"assistant","uuid":"a","message":{"content":[{"type":"tool_use","id":"m","name":%q,"input":%s}]}}`, tc.tool, tc.input),
				fmt.Sprintf(`{"type":"user","timestamp":"2026-12-17T10:00:01Z","toolUseResult":%s,"message":{"content":[{"type":"tool_result","tool_use_id":"m","content":"ok"}]}}`, tc.result),
			})
			if len(segs) != 1 || len(segs[0].Git) != tc.want {
				t.Fatalf("expected %d git entries, got %+v", tc.want, segs)
			}
			if tc.name == "background" && segs[0].Git[0].Output != "" {
				t.Fatalf("a background commit kept its output %q", segs[0].Git[0].Output)
			}
		})
	}
}
