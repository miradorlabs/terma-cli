package grok

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func FuzzGrokHistoryParse(f *testing.F) {
	if runtime.GOOS == "windows" {
		f.Skip("grok history is not read on Windows")
	}
	cwd := "/fuzz/work"
	seed := &grokLines{t: &testing.T{}, id: sessA}
	seed.user("p", 0).user("q", 1).
		tool("c1", "read_file", map[string]any{"target_file": filepath.Join(cwd, "a")}, map[string]any{"type": "ReadFile"}, "").
		tool("c2", "run_terminal_command", map[string]any{"command": "cat ~/x | grep -r y /etc 2>/dev/null"}, map[string]any{"type": "Bash", "current_dir": cwd}, "").
		tool("c3", toolSpawnSubagent, map[string]any{"prompt": "x"}, map[string]any{"type": "SubagentCompleted", "subagent_id": sessB}, "").
		tool("c4", toolTaskOutput, map[string]any{"task_ids": []string{sessB}}, nil, "rejected").
		reply("r").done(prompt1, usage("grok-4.7-build", 4, 2, nil)).
		add(map[string]any{"sessionUpdate": "subagent_finished", "child_session_id": sessB, "status": "cancelled"})
	f.Add(strings.Join(seed.out, "\n"), false)
	f.Add(strings.Join(seed.out, "\n"), true)
	f.Add(`{"params":{"_meta":{"eventId":"x-1"},"update":{"sessionUpdate":"turn_completed","usage":{"modelUsage":{"a":null}}}}}`, true)
	f.Add("{\n[\n{\"params\":1}", false)
	f.Add(`{"params":{"_meta":{"eventId":"`+sessA+`-1"},"update":{"sessionUpdate":"tool_call","toolCallId":"c","rawInput":{"command":"open file:///tmp/x.html?debug=1 file:///tmp/a#[b */*"},"_meta":{"x.ai/tool":{"name":"run_terminal_command"}}}}}`+"\n"+
		`{"params":{"_meta":{"eventId":"`+sessA+`-2"},"update":{"sessionUpdate":"tool_call_update","toolCallId":"c","status":"completed"}}}`, false)
	f.Fuzz(func(t *testing.T, updates string, forked bool) {
		tmp, _ := filepath.EvalSymlinks(t.TempDir())
		sessions, cwd := filepath.Join(tmp, "sessions"), filepath.Join(tmp, "work")
		dir := filepath.Join(sessions, groupName(cwd), sessA)
		for _, d := range []string{dir, cwd} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		summary := `{"info":{"id":"` + sessA + `","cwd":` + quoteJSON(cwd) + `},"generated_title":"t"}`
		if forked {
			summary = `{"info":{"id":"` + sessA + `","cwd":` + quoteJSON(cwd) + `},"parent_session_id":"` + sessC + `","forked_at":"2026-11-20T10:00:03Z"}`
		}
		if err := os.WriteFile(filepath.Join(dir, grokSummaryName), []byte(summary), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, grokUpdatesName), []byte(updates), 0o600); err != nil {
			t.Fatal(err)
		}
		file := agents.HistoryFile{SourceSystem: name, SessionID: sessA, Path: filepath.Join(dir, grokUpdatesName)}
		if forked {
			file.ParentSessionID, file.OneWayParent = sessC, true
		}
		pass1, pass2 := 0, 0
		err1 := readGrokHistory(context.Background(), sessions, tmp, file, agents.HistoryReadOptions{}, func(s agents.HistorySegment) error {
			pass1 += s.RecordCount
			return nil
		})
		err2 := readGrokHistory(context.Background(), sessions, tmp, file, agents.HistoryReadOptions{IncludeSupplemental: true,
			RoutesWith: func(string, string, string, bool) bool { return true }, ParentPresent: func(string) bool { return true }},
			func(s agents.HistorySegment) error {
				pass2 += s.RecordCount
				if s.RecordCount > grokHistoryBatch {
					t.Errorf("a segment carried %d records", s.RecordCount)
				}
				return nil
			})
		for _, err := range []error{err1, err2} {
			if err != nil && !errors.Is(err, errUnverifiedFork) && !errors.Is(err, errGrokLineTooLong) {
				t.Fatalf("unexpected error %v", err)
			}
		}
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("passes disagree: %v / %v", err1, err2)
		}
		if pass2 > pass1 {
			t.Fatalf("upload sent %d records, planning counted %d", pass2, pass1)
		}
	})
}

func quoteJSON(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}
