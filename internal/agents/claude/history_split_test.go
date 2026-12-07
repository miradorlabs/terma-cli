package claude

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func readClaudeHistoryLines(t *testing.T, sessionID string, lines []string) []agents.HistorySegment {
	t.Helper()
	path := filepath.Join(t.TempDir(), sessionID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: "claude", SessionID: sessionID, Path: path,
	}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return segs
}

func segmentRecords(seg agents.HistorySegment) []*logspb.LogRecord {
	return seg.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords
}

func recordsNamed(recs []*logspb.LogRecord, name string) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, lr := range recs {
		if kvStr(lr.Attributes, "event.name") == name {
			out = append(out, lr)
		}
	}
	return out
}

func TestClaudeToolResultsInsideOneRequestKeepOneAPIRequest(t *testing.T) {
	t.Parallel()
	segs := readClaudeHistoryLines(t, "sess-split", []string{
		`{"type":"user","uuid":"u-1","promptId":"p-1","sessionId":"sess-split","cwd":"/work/repo-a","gitBranch":"main","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"run the checks"}}`,
		`{"type":"assistant","uuid":"a-1","sessionId":"sess-split","cwd":"/work/repo-a","gitBranch":"main","timestamp":"2026-12-01T10:00:01Z","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":null,"content":[{"type":"thinking","thinking":"plan"}],"usage":{"input_tokens":40,"output_tokens":3,"cache_read_input_tokens":900,"cache_creation_input_tokens":60}}}`,
		`{"type":"assistant","uuid":"a-2","sessionId":"sess-split","cwd":"/work/repo-a","gitBranch":"main","timestamp":"2026-12-01T10:00:02Z","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":null,"content":[{"type":"tool_use","id":"toolu_a","name":"Bash","input":{"command":"make test"}}],"usage":{"input_tokens":40,"output_tokens":18,"cache_read_input_tokens":900,"cache_creation_input_tokens":60}}}`,
		`{"type":"user","uuid":"u-tr-a","promptId":"p-1","sessionId":"sess-split","cwd":"/work/repo-a","gitBranch":"main","timestamp":"2026-12-01T10:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":"ok"}]}}`,
		`{"type":"assistant","uuid":"a-3","sessionId":"sess-split","cwd":"/work/repo-a","gitBranch":"main","timestamp":"2026-12-01T10:00:04Z","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":null,"content":[{"type":"tool_use","id":"toolu_b","name":"Read","input":{"file_path":"/work/repo-a/go.mod"}}],"usage":{"input_tokens":40,"output_tokens":55,"cache_read_input_tokens":900,"cache_creation_input_tokens":60}}}`,
		`{"type":"user","uuid":"u-tr-b","promptId":"p-1","sessionId":"sess-split","cwd":"/work/repo-a","gitBranch":"main","timestamp":"2026-12-01T10:00:05.500Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_b","content":"module x"}]}}`,
		`{"type":"assistant","uuid":"a-4","sessionId":"sess-split","cwd":"/work/repo-a","gitBranch":"main","timestamp":"2026-12-01T10:00:06Z","requestId":"req_1","costUSD":0.02,"durationMs":5000,"message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"All checks pass."}],"usage":{"input_tokens":40,"output_tokens":210,"cache_read_input_tokens":900,"cache_creation_input_tokens":60}}}`,
		`{"type":"user","uuid":"u-2","promptId":"p-2","sessionId":"sess-split","cwd":"/work/repo-a","gitBranch":"main","timestamp":"2026-12-01T10:01:00Z","message":{"role":"user","content":"thanks"}}`,
		`{"type":"assistant","uuid":"a-5","sessionId":"sess-split","cwd":"/work/repo-a","gitBranch":"main","timestamp":"2026-12-01T10:01:01Z","requestId":"req_2","message":{"id":"msg_2","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"You're welcome."}],"usage":{"input_tokens":12,"output_tokens":7,"cache_read_input_tokens":1100,"cache_creation_input_tokens":0}}}`,
	})
	if len(segs) != 1 {
		t.Fatalf("got %d segments, want 1", len(segs))
	}
	recs := segmentRecords(segs[0])

	byReq := map[string][]*logspb.LogRecord{}
	for _, lr := range recordsNamed(recs, "api_request") {
		id := kvStr(lr.Attributes, "request_id")
		byReq[id] = append(byReq[id], lr)
	}
	if len(byReq["req_1"]) != 1 || len(byReq["req_2"]) != 1 || len(byReq) != 2 {
		t.Fatalf("api_request records by request_id = %v, want one each for req_1 and req_2", map[string]int{"req_1": len(byReq["req_1"]), "req_2": len(byReq["req_2"]), "distinct": len(byReq)})
	}
	req1 := byReq["req_1"][0]
	if got := kvInt(req1.Attributes, "output_tokens"); got != 210 {
		t.Errorf("req_1 output_tokens = %d, want 210", got)
	}
	if got := kvInt(req1.Attributes, "input_tokens"); got != 40 {
		t.Errorf("req_1 input_tokens = %d, want 40", got)
	}
	if got := kvInt(req1.Attributes, "cache_read_tokens"); got != 900 {
		t.Errorf("req_1 cache_read_tokens = %d, want 900", got)
	}
	if got := kvStr(req1.Attributes, "stop_reason"); got != "end_turn" {
		t.Errorf("req_1 stop_reason = %q, want end_turn", got)
	}
	if got := kvStr(req1.Attributes, "prompt.id"); got != "p-1" {
		t.Errorf("req_1 prompt.id = %q, want p-1", got)
	}
	if got := kvInt(req1.Attributes, "duration_ms"); got != 5000 {
		t.Errorf("req_1 duration_ms = %d, want 5000", got)
	}
	if want := uint64(time.Date(2026, 12, 1, 10, 0, 6, 0, time.UTC).UnixNano()); req1.TimeUnixNano != want {
		t.Errorf("req_1 time = %d, want %d", req1.TimeUnixNano, want)
	}
	req2 := byReq["req_2"][0]
	if got := kvInt(req2.Attributes, "output_tokens"); got != 7 {
		t.Errorf("req_2 output_tokens = %d, want 7", got)
	}
	if got := kvStr(req2.Attributes, "prompt.id"); got != "p-2" {
		t.Errorf("req_2 prompt.id = %q, want p-2", got)
	}

	results := recordsNamed(recs, "tool_result")
	if len(results) != 2 {
		t.Fatalf("got %d tool_result records, want 2", len(results))
	}
	wantTools := []struct {
		id, name, input string
		durationMs      int64
	}{
		{"toolu_a", "Bash", `{"command":"make test"}`, 1000},
		{"toolu_b", "Read", `{"file_path":"/work/repo-a/go.mod"}`, 1500},
	}
	for i, want := range wantTools {
		got := results[i].Attributes
		if kvStr(got, "tool_use_id") != want.id || kvStr(got, "tool_name") != want.name || kvStr(got, "tool_input") != want.input {
			t.Errorf("tool_result %d = %s/%s/%s, want %s/%s/%s", i, kvStr(got, "tool_use_id"), kvStr(got, "tool_name"), kvStr(got, "tool_input"), want.id, want.name, want.input)
		}
		if d := kvInt(got, "duration_ms"); d != want.durationMs {
			t.Errorf("tool_result %s duration_ms = %d, want %d", want.id, d, want.durationMs)
		}
		if p := kvStr(got, "prompt.id"); p != "p-1" {
			t.Errorf("tool_result %s prompt.id = %q, want p-1", want.id, p)
		}
	}

	var order []string
	for _, lr := range recs {
		name := kvStr(lr.Attributes, "event.name")
		if name == "user_prompt" || name == "api_request" || name == "assistant_response" {
			order = append(order, name+":"+cmp.Or(kvStr(lr.Attributes, "request_id"), kvStr(lr.Attributes, "prompt")))
		}
	}
	wantOrder := "user_prompt:run the checks api_request:req_1 assistant_response:req_1 user_prompt:thanks api_request:req_2 assistant_response:req_2"
	if got := strings.Join(order, " "); got != wantOrder {
		t.Errorf("record order = %s, want %s", got, wantOrder)
	}
	for i := 1; i < len(recs); i++ {
		if kvInt(recs[i].Attributes, "event.sequence") <= kvInt(recs[i-1].Attributes, "event.sequence") {
			t.Errorf("event.sequence not increasing at record %d", i)
		}
	}

	responses := recordsNamed(recs, "assistant_response")
	if len(responses) != 2 {
		t.Fatalf("got %d assistant_response records, want 2", len(responses))
	}
	if got := kvStr(responses[0].Attributes, "response"); got != "All checks pass." || kvStr(responses[0].Attributes, "request_id") != "req_1" {
		t.Errorf("first assistant_response = %q for %q, want req_1's reply", got, kvStr(responses[0].Attributes, "request_id"))
	}
	if got := kvStr(responses[1].Attributes, "response"); got != "You're welcome." || kvStr(responses[1].Attributes, "request_id") != "req_2" {
		t.Errorf("second assistant_response = %q for %q, want req_2's reply", got, kvStr(responses[1].Attributes, "request_id"))
	}
}

func TestClaudeMetaUserLineInsideRequestKeepsOneAPIRequest(t *testing.T) {
	t.Parallel()
	segs := readClaudeHistoryLines(t, "sess-meta", []string{
		`{"type":"assistant","uuid":"a-1","sessionId":"sess-meta","cwd":"/work/repo-a","timestamp":"2026-12-01T10:00:01Z","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"plan"}],"usage":{"input_tokens":20,"output_tokens":4}}}`,
		`{"type":"user","uuid":"u-meta","isMeta":true,"sessionId":"sess-meta","cwd":"/work/repo-a","timestamp":"2026-12-01T10:00:02Z","message":{"role":"user","content":"<system-reminder>caveat</system-reminder>"}}`,
		`{"type":"user","uuid":"u-meta-other","isMeta":true,"sessionId":"sess-meta","cwd":"/work/repo-b","timestamp":"2026-12-01T10:00:02.500Z","message":{"role":"user","content":"meta from another directory"}}`,
		`{"type":"assistant","uuid":"a-2","sessionId":"sess-meta","cwd":"/work/repo-a","timestamp":"2026-12-01T10:00:03Z","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":20,"output_tokens":90}}}`,
	})
	if len(segs) != 1 {
		t.Fatalf("got %d segments, want 1", len(segs))
	}
	calls := recordsNamed(segmentRecords(segs[0]), "api_request")
	if len(calls) != 1 {
		t.Fatalf("got %d api_request records, want 1", len(calls))
	}
	if got := kvInt(calls[0].Attributes, "output_tokens"); got != 90 {
		t.Errorf("output_tokens = %d, want 90", got)
	}
}

func TestClaudePendingCallClosesBeforeRecordsFromAnotherSegment(t *testing.T) {
	t.Parallel()
	segs := readClaudeHistoryLines(t, "sess-move", []string{
		`{"type":"user","uuid":"u-1","promptId":"p-1","sessionId":"sess-move","cwd":"/work/repo-a","gitBranch":"one","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"start"}}`,
		`{"type":"assistant","uuid":"a-1","sessionId":"sess-move","cwd":"/work/repo-a","gitBranch":"one","timestamp":"2026-12-01T10:00:01Z","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"first"}],"usage":{"input_tokens":5,"output_tokens":11}}}`,
		`{"type":"user","uuid":"u-2","promptId":"p-2","sessionId":"sess-move","cwd":"/work/repo-a","gitBranch":"two","timestamp":"2026-12-01T10:01:00Z","message":{"role":"user","content":"on a new branch"}}`,
		`{"type":"assistant","uuid":"a-2","sessionId":"sess-move","cwd":"/work/repo-a","gitBranch":"two","timestamp":"2026-12-01T10:01:01Z","requestId":"req_2","message":{"id":"msg_2","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"second"}],"usage":{"input_tokens":5,"output_tokens":12}}}`,
		`{"type":"user","uuid":"u-3","promptId":"p-3","sessionId":"sess-move","cwd":"/work/repo-b","gitBranch":"two","timestamp":"2026-12-01T10:02:00Z","message":{"role":"user","content":[{"type":"text","text":"in another repo"}]}}`,
		`{"type":"assistant","uuid":"a-3","sessionId":"sess-move","cwd":"/work/repo-b","gitBranch":"two","timestamp":"2026-12-01T10:02:01Z","requestId":"req_3","message":{"id":"msg_3","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"third"}],"usage":{"input_tokens":5,"output_tokens":13}}}`,
	})
	want := []struct {
		cwd, branch, req string
		prompt           string
	}{
		{"/work/repo-a", "one", "req_1", "start"},
		{"/work/repo-a", "two", "req_2", "on a new branch"},
		{"/work/repo-b", "two", "req_3", "in another repo"},
	}
	if len(segs) != len(want) {
		t.Fatalf("got %d segments, want %d", len(segs), len(want))
	}
	for i, w := range want {
		seg := segs[i]
		if seg.Cwd != w.cwd || seg.FallbackBranch != w.branch {
			t.Errorf("segment %d = %s@%s, want %s@%s", i, seg.Cwd, seg.FallbackBranch, w.cwd, w.branch)
		}
		recs := segmentRecords(seg)
		calls := recordsNamed(recs, "api_request")
		prompts := recordsNamed(recs, "user_prompt")
		if len(calls) != 1 || kvStr(calls[0].Attributes, "request_id") != w.req {
			t.Errorf("segment %d holds %d api_request records, want only %s", i, len(calls), w.req)
		}
		if len(prompts) != 1 || kvStr(prompts[0].Attributes, "prompt") != w.prompt {
			t.Errorf("segment %d holds %d user_prompt records, want only %q", i, len(prompts), w.prompt)
		}
	}
}
