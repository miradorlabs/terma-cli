package antigravity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestAntigravityReducedDirectCallGoesWithoutArguments(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"write_file":  {"Path": "a.txt", "Content": strings.Repeat("x", hookrun.MaxInput)},
		"run_command": {"CommandLine": strings.Repeat("x", hookrun.MaxInput)},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
			g.write(1)
			g.hook(preInvocation, begin("1"))
			g.write(2)
			raw, _ := json.Marshal(args)
			g.hook(postToolUse, toolUse(2, name, string(raw)))
			got := g.drain()
			calls := got[semconv.TermaToolCallEvent]
			if len(calls) != 1 || calls[0].Attrs[semconv.GenAIToolNameKey] != name {
				t.Fatalf("calls = %+v, want one %s", calls, name)
			}
			if sent, ok := calls[0].Attrs[semconv.GenAIToolCallArgumentsKey]; ok {
				t.Errorf("incomplete arguments were sent as the call's own: %v", sent)
			}
			if touched := got[semconv.TermaFilesTouchedEvent]; (len(touched) == 1) != (name == "write_file") {
				t.Errorf("touched = %+v", touched)
			}
		})
	}
}

func TestAntigravityReducedACPCallIsSentOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		size      int
		arguments bool
	}{
		{"from the transcript", 5 << 20, true},
		{"from the hook when the transcript line is too long", antigravityLineLimit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
			appData := filepath.Join(g.stateDir, "appdata")
			g.transcript = filepath.Join(appData, "brain", g.id, ".system_generated", "logs", antigravityTranscriptName)
			if err := os.MkdirAll(filepath.Dir(g.transcript), 0o700); err != nil {
				t.Fatal(err)
			}
			transcript, db := g.transcript, filepath.Join(appData, "conversations", g.id+".db")
			run := func(h func(context.Context, hookrun.Env) error, extra string) {
				t.Helper()
				g.transcript = db
				defer func() { g.transcript = transcript }()
				g.hook(h, extra)
			}
			args, _ := json.Marshal(map[string]any{"TargetFile": filepath.Join(g.root, "a.go"), "CodeContent": strings.Repeat("x", tc.size)})
			g.lines = nil
			run(preInvocation, `"invocationNum":1,"initialNumSteps":0`)
			g.add(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:00:00Z","content":"write it"}`,
				`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:01Z","model":"m","tool_calls":[{"name":"write_to_file","args":`+string(args)+`}]}`)
			run(postToolUse, toolUse(2, "write_to_file", string(args)))
			run(postInvocation, `"invocationNum":1,"initialNumSteps":2`)
			got := g.drain()
			calls := got[semconv.TermaToolCallEvent]
			if len(calls) != 1 || calls[0].Attrs[semconv.GenAIToolCallIDKey] != "step-2" {
				t.Fatalf("calls = %d, want step-2 once", len(calls))
			}
			sent, ok := calls[0].Attrs[semconv.GenAIToolCallArgumentsKey].(map[string]any)
			if ok != tc.arguments {
				t.Fatalf("arguments sent = %v, want %v", ok, tc.arguments)
			}
			if text, _ := sent["CodeContent"].(string); ok && !strings.HasSuffix(text, " chars]") {
				t.Errorf("the cut content is not marked: %d bytes", len(text))
			}
			touched := got[semconv.TermaFilesTouchedEvent]
			if len(touched) != 1 || hookruntest.Joined(touched[0].Attrs[semconv.TermaFilesPathsKey]) != "a.go" {
				t.Errorf("touched = %+v, want a.go once", touched)
			}
		})
	}
}
