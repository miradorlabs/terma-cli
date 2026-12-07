package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestClaudeHistoryKeepsOneRequestWholeAcrossAToolResult(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "sess-split.jsonl")
	head := `"sessionId":"sess-split","cwd":"/work/repo","version":"2.1.301","entrypoint":"cli"`
	chunk := func(uuid, at, content, usage string) string {
		return `{"type":"assistant","uuid":"` + uuid + `",` + head + `,"timestamp":"` + at + `","requestId":"req_A","message":{"id":"msg_A","role":"assistant","model":"claude-opus-5-5","content":[` + content + `],"usage":` + usage + `}}`
	}
	early := `{"input_tokens":3,"output_tokens":8,"cache_read_input_tokens":4000,"cache_creation_input_tokens":900}`
	final := `{"input_tokens":3,"output_tokens":812,"cache_read_input_tokens":4000,"cache_creation_input_tokens":900}`
	lines := []string{
		`{"type":"user","uuid":"u-1","promptId":"p-1",` + head + `,"timestamp":"2026-12-01T10:00:00.000Z","message":{"role":"user","content":"made-up prompt"}}`,
		chunk("a-1", "2026-12-01T10:00:01.000Z", `{"type":"thinking","thinking":"made-up"}`, early),
		chunk("a-2", "2026-12-01T10:00:02.000Z", `{"type":"text","text":"made-up reply"}`, early),
		chunk("a-3", "2026-12-01T10:00:03.000Z", `{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"/work/repo/a.go"}}`, early),
		`{"type":"user","uuid":"u-tr-1","promptId":"p-1",` + head + `,"timestamp":"2026-12-01T10:00:04.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"made-up file"}]}}`,
		strings.Replace(chunk("a-4", "2026-12-01T10:00:09.000Z", `{"type":"tool_use","id":"toolu_2","name":"Edit","input":{"file_path":"/work/repo/a.go"}}`, final), `"model":"claude-opus-5-5",`, `"model":"claude-opus-5-5","stop_reason":"tool_use",`, 1),
		`{"type":"user","uuid":"u-tr-2","promptId":"p-1",` + head + `,"timestamp":"2026-12-01T10:00:10.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"made-up edit"}]}}`,
		`{"type":"assistant","uuid":"b-1",` + head + `,"timestamp":"2026-12-01T10:00:12.000Z","requestId":"req_B","message":{"id":"msg_B","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"made-up done"}],"usage":{"input_tokens":5,"output_tokens":40,"cache_read_input_tokens":4900,"cache_creation_input_tokens":0}}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{SourceSystem: "claude", SessionID: "sess-split", Path: path},
		agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
			segs = append(segs, seg)
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	requests := map[string][]int64{}
	for _, seg := range segs {
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					if kvStr(lr.Attributes, "event.name") == "api_request" {
						id := kvStr(lr.Attributes, "request_id")
						requests[id] = append(requests[id], kvInt(lr.Attributes, "output_tokens"))
					}
				}
			}
		}
	}
	if got := requests["req_A"]; len(got) != 1 || got[0] != 812 {
		t.Fatalf("req_A api_request output tokens = %v; want one record with the request's 812", got)
	}
	if got := requests["req_B"]; len(got) != 1 || got[0] != 40 {
		t.Fatalf("req_B api_request output tokens = %v; want one record with 40", got)
	}
}
