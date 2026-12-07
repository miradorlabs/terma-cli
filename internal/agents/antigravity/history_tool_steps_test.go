package antigravity

import (
	"maps"
	"slices"
	"strconv"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func toolStepLine(step int, kind, status, extra string) string {
	return `{"step_index":` + strconv.Itoa(step) + `,"source":"SYSTEM","type":"` + kind + `","status":"` + status + `","created_at":"2026-11-20T16:51:48Z"` + extra + `}`
}

func historyToolSteps(t *testing.T, lines ...string) []historyRecord {
	t.Helper()
	g, root, opts := collectedRig(t)
	for _, name := range []string{"made-up/new.go", "made-up/old.go", "a.go", "b.go", "c.go", "d.go"} {
		hookruntest.WriteFile(t, root, name, "made-up\n")
	}
	return historyToolStepsIn(t, g, root, opts, lines...)
}

func historyToolStepsIn(t *testing.T, g *historyRig, root string, opts agents.HistoryReadOptions, lines ...string) []historyRecord {
	t.Helper()
	g.conversation(histA, append([]string{`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T16:00:00Z","content":"made-up"}`}, lines...)...)
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	records, count := g.read(histA, opts)
	if _, estimate := g.read(histA, planOf(opts)); estimate != count || count != len(records) {
		t.Fatalf("pass 1 counted %d, pass 2 sent %d records counting %d", estimate, len(records), count)
	}
	return records
}

func toolNames(records map[string]historyRecord) map[string]string {
	names := map[string]string{}
	for id, r := range records {
		names[id] = r.str(semconv.GenAIToolNameKey)
	}
	return names
}

func wantToolCall(t *testing.T, calls map[string]historyRecord, id, name, status string) {
	t.Helper()
	c, ok := calls[id]
	if !ok {
		t.Fatalf("no tool call %s in %v", id, toolNames(calls))
	}
	if c.str(semconv.GenAIToolNameKey) != name || c.str(semconv.TermaOperationStatusKey) != status || c.str(semconv.TermaTurnIDKey) != "turn-1" {
		t.Errorf("%s = %s/%s/%s, want %s/%s/turn-1", id, c.str(semconv.GenAIToolNameKey), c.str(semconv.TermaOperationStatusKey), c.str(semconv.TermaTurnIDKey), name, status)
	}
	step, _ := c.attr(semconv.TermaStepIndexKey)
	if want, _ := strconv.ParseInt(id[len("step-"):], 10, 64); step.GetIntValue() != want {
		t.Errorf("%s step index = %v", id, step)
	}
	if _, ok := c.attr(semconv.GenAIToolCallArgumentsKey); !ok {
		t.Errorf("%s lost its arguments", id)
	}
}

func wantTouched(t *testing.T, touched map[string]historyRecord, id, name, path string) {
	t.Helper()
	r, ok := touched[id]
	if !ok {
		t.Fatalf("no files touched for %s in %v", id, toolNames(touched))
	}
	paths, _ := r.attr(semconv.TermaFilesPathsKey)
	step, _ := r.attr(semconv.TermaStepIndexKey)
	vals := paths.GetArrayValue().GetValues()
	if r.str(semconv.GenAIToolNameKey) != name || len(vals) != 1 || vals[0].GetStringValue() != path || "step-"+strconv.FormatInt(step.GetIntValue(), 10) != id {
		t.Errorf("%s files touched = %s %v step %v, want %s %s", id, r.str(semconv.GenAIToolNameKey), paths, step, name, path)
	}
}

func TestAntigravityHistorySendsCodeActionEdits(t *testing.T) {
	write := `{"name":"write_to_file","args":{"TargetFile":"made-up/new.go","CodeContent":"package x"}}`
	replace := `{"name":"replace_file_content","args":{"TargetFile":"made-up/old.go","ReplacementContent":"y"}}`
	records := historyToolSteps(t,
		callLine(1, write),
		toolStepLine(2, "CODE_ACTION", "DONE", ""),
		callLine(3, replace),
		toolStepLine(4, "CODE_ACTION", "ERROR", `,"error":"permission denied"`),
		replyLine(5))
	calls := byToolCallID(records, semconv.TermaToolCallEvent)
	if len(calls) != 2 {
		t.Fatalf("tool calls = %v, want step-2 and step-4", toolNames(calls))
	}
	wantToolCall(t, calls, "step-2", "write_to_file", "completed")
	wantToolCall(t, calls, "step-4", "replace_file_content", "error")
	touched := byToolCallID(records, semconv.TermaFilesTouchedEvent)
	if len(touched) != 1 {
		t.Fatalf("files touched = %v, want only the edit that ran", toolNames(touched))
	}
	wantTouched(t, touched, "step-2", "write_to_file", "made-up/new.go")
}

func TestAntigravityHistorySendsSubagentInvocations(t *testing.T) {
	invoke := `{"name":"invoke_subagent","args":{"Prompt":"made-up"}}`
	records := historyToolSteps(t,
		callLine(1, invoke),
		toolStepLine(2, "INVOKE_SUBAGENT", "DONE", `,"content":"made-up"`),
		callLine(3, invoke),
		toolStepLine(4, "INVOKE_SUBAGENT", "INVALID", ""),
		replyLine(5))
	calls := byToolCallID(records, semconv.TermaToolCallEvent)
	if len(calls) != 2 {
		t.Fatalf("tool calls = %v, want step-2 and step-4", toolNames(calls))
	}
	wantToolCall(t, calls, "step-2", "invoke_subagent", "completed")
	wantToolCall(t, calls, "step-4", "invoke_subagent", "error")
}

func TestAntigravityHistoryMixedBatchKeepsEachCallOnItsStep(t *testing.T) {
	run := `{"name":"run_command","args":{"CommandLine":"made-up"}}`
	for _, tc := range []struct {
		name, first, kind, path string
	}{
		{"code action then generic", `{"name":"write_to_file","args":{"TargetFile":"made-up/new.go","CodeContent":"x"}}`, "CODE_ACTION", "made-up/new.go"},
		{"subagent then generic", `{"name":"invoke_subagent","args":{"Prompt":"made-up"}}`, "INVOKE_SUBAGENT", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := historyToolSteps(t,
				callLine(1, tc.first, run),
				toolStepLine(2, tc.kind, "DONE", ""),
				`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T16:51:49Z","content":"made-up stdout"}`,
				replyLine(4))
			calls := byToolCallID(records, semconv.TermaToolCallEvent)
			if len(calls) != 2 {
				t.Fatalf("tool calls = %v, want step-2 and step-3", toolNames(calls))
			}
			first := map[string]string{"CODE_ACTION": "write_to_file", "INVOKE_SUBAGENT": "invoke_subagent"}[tc.kind]
			wantToolCall(t, calls, "step-2", first, "completed")
			wantToolCall(t, calls, "step-3", "run_command", "completed")
			if args, _ := calls["step-3"].attr(semconv.GenAIToolCallArgumentsKey); !slices.ContainsFunc(args.GetKvlistValue().GetValues(), func(kv *commonpb.KeyValue) bool {
				return kv.GetKey() == "CommandLine" && kv.GetValue().GetStringValue() == "made-up"
			}) {
				t.Errorf("step-3 arguments = %v, want run_command's", args)
			}
			touched := byToolCallID(records, semconv.TermaFilesTouchedEvent)
			if tc.path == "" && len(touched) != 0 {
				t.Errorf("files touched = %v, want none", toolNames(touched))
			}
			if tc.path != "" {
				if len(touched) != 1 {
					t.Fatalf("files touched = %v, want only step-2", toolNames(touched))
				}
				wantTouched(t, touched, "step-2", first, tc.path)
			}
			results := byToolCallID(records, semconv.TermaToolResultEvent)
			if len(results) != 1 || results["step-3"].str(semconv.GenAIToolCallResultKey) != "made-up stdout" {
				t.Errorf("results = %v, want the stdout on step-3 only", results)
			}
		})
	}
}

func TestAntigravityHistoryCallsThatNeverRanStayOut(t *testing.T) {
	edit := func(path string) string {
		return `{"name":"write_to_file","args":{"TargetFile":"` + path + `","CodeContent":"x"}}`
	}
	run := `{"name":"run_command","args":{"CommandLine":"made-up"}}`
	for _, tc := range []struct {
		name  string
		lines []string
		want  map[string]string
	}{
		{"a batch cut short by the next planner", []string{
			callLine(1, edit("a.go"), edit("b.go"), edit("c.go")),
			toolStepLine(2, "CODE_ACTION", "DONE", ""),
			callLine(3, run),
			toolStepLine(4, "GENERIC", "DONE", `,"content":"made-up"`),
		}, map[string]string{"step-2": "write_to_file", "step-4": "run_command"}},
		{"a batch cut short by a new prompt", []string{
			callLine(1, edit("a.go"), edit("b.go"), edit("c.go"), edit("d.go")),
			`{"step_index":2,"type":"USER_INPUT","created_at":"2026-11-20T16:00:02Z","content":"made-up"}`,
			toolStepLine(3, "GENERIC", "DONE", `,"content":"made-up"`),
			callLine(4, run),
			toolStepLine(5, "GENERIC", "DONE", `,"content":"made-up"`),
		}, map[string]string{"step-5": "run_command"}},
		{"a system message after an edit that never ran", []string{
			callLine(1, edit("a.go")),
			toolStepLine(2, "SYSTEM_MESSAGE", "DONE", ""),
			callLine(3, run),
			toolStepLine(4, "GENERIC", "DONE", `,"content":"made-up"`),
		}, map[string]string{"step-4": "run_command"}},
		{"a canceled call inside a batch", []string{
			callLine(1, edit("a.go"), run),
			toolStepLine(2, "CODE_ACTION", "CANCELED", ""),
			toolStepLine(3, "GENERIC", "DONE", `,"content":"made-up"`),
		}, map[string]string{"step-3": "run_command"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := historyToolSteps(t, append(tc.lines, replyLine(9))...)
			calls := toolNames(byToolCallID(records, semconv.TermaToolCallEvent))
			if !maps.Equal(calls, tc.want) {
				t.Errorf("tool calls = %v, want %v", calls, tc.want)
			}
			touched := toolNames(byToolCallID(records, semconv.TermaFilesTouchedEvent))
			for id := range touched {
				if tc.want[id] != "write_to_file" {
					t.Errorf("files touched for %s, a step no edit ran on: %v", id, touched)
				}
			}
		})
	}
}

func TestAntigravityHistoryWithholdsAnExcludedEditsContent(t *testing.T) {
	g, root, opts := collectedRig(t)
	excluded := excludedFile(t)
	write := `{"name":"write_to_file","args":{"TargetFile":"` + hookruntest.InJSON(excluded) + `","CodeContent":"made-up secret"}}`
	run := `{"name":"run_command","args":{"CommandLine":"made-up"}}`
	records := historyToolStepsIn(t, g, root, opts,
		callLine(1, write, run),
		toolStepLine(2, "CODE_ACTION", "DONE", ""),
		toolStepLine(3, "GENERIC", "DONE", `,"content":"made-up stdout"`),
		replyLine(4))
	calls := byToolCallID(records, semconv.TermaToolCallEvent)
	if got := toolNames(calls); !maps.Equal(got, map[string]string{"step-2": "write_to_file", "step-3": "run_command"}) {
		t.Fatalf("tool calls = %v, want the excluded edit kept as a call", got)
	}
	if _, ok := calls["step-2"].attr(semconv.GenAIToolCallArgumentsKey); ok {
		t.Error("the edit into an excluded repository sent its arguments")
	}
	if _, ok := calls["step-3"].attr(semconv.GenAIToolCallArgumentsKey); !ok {
		t.Error("the admitted command in the same batch lost its arguments")
	}
	if results := byToolCallID(records, semconv.TermaToolResultEvent); len(results) != 0 {
		t.Errorf("results = %v, want every result in a batch with an excluded call withheld", toolNames(results))
	}
}
