package claude

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const (
	orderTestOrigID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	orderTestForkID = "11111111-2222-3333-4444-555555555555"
)

func orderTestLine(typ, extra, body string) string {
	return `{"type":"` + typ + `","sessionId":"` + orderTestForkID + `","cwd":"/work/repo-a","timestamp":"2026-11-20T10:00:00Z"` + extra + `,"message":` + body + `}`
}

func readOrderTestFork(t *testing.T, lines []string) ([]claudeTestEvent, []int64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), orderTestForkID+".jsonl")
	writeClaudeTranscript(t, path, lines)
	var seqs []int64
	err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{SourceSystem: "claude", SessionID: orderTestForkID, Path: path}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					seqs = append(seqs, kvInt(lr.GetAttributes(), "event.sequence"))
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	events, _ := readClaudeTestEvents(t, agents.HistoryFile{SourceSystem: "claude", SessionID: orderTestForkID, Path: path})
	return events, seqs
}

func orderTestPrompts(events []claudeTestEvent) []string {
	var prompts []string
	for _, ev := range events {
		if ev.name == "user_prompt" {
			prompts = append(prompts, ev.attrs["prompt"])
		}
	}
	return prompts
}

func TestClaudeForkCopiedSyntheticOrBrokenAssistantLinesDoNotEndTheCopiedPrefix(t *testing.T) {
	t.Parallel()
	copiedAPI := `,"requestSessionId":"` + orderTestOrigID + `"`
	events, _ := readOrderTestFork(t, []string{
		orderTestLine("user", `,"uuid":"cu1"`, `{"role":"user","content":"COPIED_FIRST_PROMPT"}`),
		orderTestLine("assistant", `,"uuid":"cs1"`, `{"id":"cs1","role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"No response requested."}]}`),
		orderTestLine("assistant", `,"uuid":"cs2","isApiErrorMessage":true`+copiedAPI, `{"id":"cs2","role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: 529"}]}`),
		`{"type":"assistant","sessionId":"` + orderTestForkID + `","uuid":"cb1"}`,
		orderTestLine("assistant", `,"uuid":"cb2"`, `null`),
		orderTestLine("assistant", `,"uuid":"cb3"`, `{}`),
		orderTestLine("assistant", `,"uuid":"cb4"`, `"not an object"`),
		orderTestLine("user", `,"uuid":"cu2"`, `{"role":"user","content":"COPIED_SECOND_PROMPT"}`),
		orderTestLine("assistant", `,"uuid":"ca1","requestId":"r-copied"`+copiedAPI, `{"id":"cm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"COPIED_REPLY"}],"usage":{"input_tokens":1000,"output_tokens":500}}`),
		orderTestLine("user", `,"uuid":"nu1"`, `{"role":"user","content":"NEW_PROMPT"}`),
		orderTestLine("assistant", `,"uuid":"na1","requestId":"r-new"`, `{"id":"nm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"NEW_REPLY"}],"usage":{"input_tokens":10,"output_tokens":5}}`),
	})
	if got := strings.Join(orderTestPrompts(events), ","); got != "NEW_PROMPT" {
		t.Errorf("user prompts = %s, want only NEW_PROMPT", got)
	}
	var calls []string
	for _, ev := range events {
		if ev.name == "api_request" || ev.name == "api_error" {
			calls = append(calls, ev.name+":"+ev.attrs["request_id"])
		}
	}
	if strings.Join(calls, ",") != "api_request:r-new" {
		t.Errorf("model calls = %v, want only api_request:r-new", calls)
	}
}

func TestClaudeForkKeepsANewPromptWhoseRequestFailed(t *testing.T) {
	t.Parallel()
	copiedAPI := `,"requestSessionId":"` + orderTestOrigID + `"`
	copied := []string{
		orderTestLine("user", `,"uuid":"cu1"`, `{"role":"user","content":"COPIED_PROMPT"}`),
		orderTestLine("assistant", `,"uuid":"ca1","requestId":"r-copied"`+copiedAPI, `{"id":"cm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"COPIED_REPLY"}],"usage":{"input_tokens":1000,"output_tokens":500}}`),
		orderTestLine("user", `,"uuid":"cu2"`, `{"role":"user","content":"COPIED_TAIL_PROMPT"}`),
	}
	t.Run("retry succeeds", func(t *testing.T) {
		t.Parallel()
		events, _ := readOrderTestFork(t, append(append([]string{}, copied...),
			orderTestLine("user", `,"uuid":"nu1"`, `{"role":"user","content":"NEW_PROMPT_1"}`),
			orderTestLine("assistant", `,"uuid":"ne1","isApiErrorMessage":true`, `{"id":"ne1","role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: 529"}]}`),
			orderTestLine("user", `,"uuid":"nu2"`, `{"role":"user","content":"NEW_PROMPT_2"}`),
			orderTestLine("assistant", `,"uuid":"na1","requestId":"r-new"`, `{"id":"nm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"NEW_REPLY"}],"usage":{"input_tokens":10,"output_tokens":5}}`),
		))
		if got := strings.Join(orderTestPrompts(events), ","); got != "NEW_PROMPT_1,NEW_PROMPT_2" {
			t.Errorf("user prompts = %s, want NEW_PROMPT_1,NEW_PROMPT_2", got)
		}
	})
	t.Run("no reply before the file ends", func(t *testing.T) {
		t.Parallel()
		events, _ := readOrderTestFork(t, append(append([]string{}, copied...),
			orderTestLine("user", `,"uuid":"nu1"`, `{"role":"user","content":"NEW_PROMPT_1"}`),
		))
		if got := strings.Join(orderTestPrompts(events), ","); got != "NEW_PROMPT_1" {
			t.Errorf("user prompts = %s, want only NEW_PROMPT_1", got)
		}
	})
}

func TestClaudeForkNullForkedFromStillTrimsTheCopiedTailPrompt(t *testing.T) {
	t.Parallel()
	for _, forkedFrom := range []string{`null`, `{}`} {
		t.Run(forkedFrom, func(t *testing.T) {
			t.Parallel()
			events, _ := readOrderTestFork(t, []string{
				orderTestLine("user", `,"uuid":"cu1"`, `{"role":"user","content":"COPIED_FIRST_PROMPT"}`),
				orderTestLine("assistant", `,"uuid":"ca1","requestId":"r-copied","requestSessionId":"`+orderTestOrigID+`","forkedFrom":`+forkedFrom, `{"id":"cm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"COPIED_REPLY"}],"usage":{"input_tokens":1000,"output_tokens":500}}`),
				orderTestLine("user", `,"uuid":"cu2"`, `{"role":"user","content":"COPIED_TAIL_PROMPT"}`),
				orderTestLine("user", `,"uuid":"nu1"`, `{"role":"user","content":"NEW_PROMPT"}`),
				orderTestLine("assistant", `,"uuid":"na1","requestId":"r-new"`, `{"id":"nm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"NEW_REPLY"}],"usage":{"input_tokens":10,"output_tokens":5}}`),
			})
			if got := strings.Join(orderTestPrompts(events), ","); got != "NEW_PROMPT" {
				t.Errorf("user prompts = %s, want only NEW_PROMPT", got)
			}
		})
	}
}

func TestClaudeForkEventSequenceStartsAtOneWithoutGaps(t *testing.T) {
	t.Parallel()
	copiedAPI := `,"requestSessionId":"` + orderTestOrigID + `"`
	var lines []string
	for _, turn := range []string{"1", "2", "3"} {
		lines = append(lines,
			orderTestLine("user", `,"uuid":"cu`+turn+`"`, `{"role":"user","content":"COPIED_PROMPT_`+turn+`"}`),
			orderTestLine("assistant", `,"uuid":"ca`+turn+`","requestId":"r-copied-`+turn+`"`+copiedAPI, `{"id":"cm`+turn+`","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"COPIED_REPLY"}],"usage":{"input_tokens":1000,"output_tokens":500}}`),
		)
	}
	for _, turn := range []string{"1", "2"} {
		lines = append(lines,
			orderTestLine("user", `,"uuid":"nu`+turn+`"`, `{"role":"user","content":"NEW_PROMPT_`+turn+`"}`),
			orderTestLine("assistant", `,"uuid":"na`+turn+`","requestId":"r-new-`+turn+`"`, `{"id":"nm`+turn+`","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"NEW_REPLY"}],"usage":{"input_tokens":10,"output_tokens":5}}`),
		)
	}
	events, seqs := readOrderTestFork(t, lines)
	if got := strings.Join(orderTestPrompts(events), ","); got != "NEW_PROMPT_1,NEW_PROMPT_2" {
		t.Fatalf("user prompts = %s, want NEW_PROMPT_1,NEW_PROMPT_2", got)
	}
	if len(seqs) != 6 {
		t.Fatalf("got %d records, want 6 (2 prompts, 2 api_requests, 2 responses)", len(seqs))
	}
	for i, seq := range seqs {
		if seq != int64(i+1) {
			t.Fatalf("event.sequence = %v, want 1..%d with no gaps", seqs, len(seqs))
		}
	}
}
