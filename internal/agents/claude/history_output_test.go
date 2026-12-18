package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestHistoryClaudeLiveOutput(t *testing.T) {
	const patch = `[{"oldStart":1,"oldLines":1,"newStart":1,"newLines":1,"lines":["-seed=CYAN_WREN","+seed=GOLD_WREN"]}]`
	for _, tc := range []struct {
		name, tool, result, key, want string
		failed                        bool
	}{
		{"read", "Read", `{"file":{"content":"seed=CYAN_WREN\n"}}`, "content", "seed=CYAN_WREN\n", false},
		{"write", "Write", `{"content":"ROSE_NEST\n","originalFile":"UNSENT"}`, "content", "ROSE_NEST\n", false},
		{"edit", "Edit", `{"structuredPatch": ` + patch + `,"originalFile":"UNSENT"}`, "diff", patch, false},
		{"shell", "Bash", `{"stdout":"RESULT_AMBER_83","stderr":"UNSENT","persistedOutputPath":"/UNSENT"}`, "output", "RESULT_AMBER_83", false},
		{"empty", "Bash", `{"stdout":""}`, "output", "", false},
		{"failed", "Bash", `{"stdout":"UNSENT"}`, "", "", true},
		{"other", "Grep", `{"stdout":"UNSENT"}`, "", "", false},
		{"missing", "Bash", `null`, "", "", false},
		{"limit", "Bash", `{"stdout":"` + strings.Repeat("a", 30000) + `"}`, "output", strings.Repeat("a", 30000), false},
		{"fetch", "WebFetch", `{"result":"The main heading of this page is \"Example Domain\"" }`, "output", `The main heading of this page is "Example Domain"`, false},
		{"search", "WebSearch", `{"results":["UNSENT"]}`, "output", "Fictional Quail Aviary 118", false},
		{"mcp text", "mcp__orchard__plume", `[{"type":"text","text":"OPAL_TERN_714\npearl"},{"type":"text","text":"RUBY_OWL_835"}]`, "output", "OPAL_TERN_714\npearl\nRUBY_OWL_835", false},
		{"mcp string", "mcp__orchard__plume", `"{\"sample\":true}"`, "output", `{"sample":true}`, false},
		{"child", "Read", `null`, "content", "SILVER_PLUME_429\n", false},
		{"agent", "Agent", `{"content":"UNSENT"}`, "", "", false},
		{"glob", "Glob", `{"filenames":["UNSENT"]}`, "", "", false},
		{"toolsearch", "ToolSearch", `{"matches":["UNSENT"]}`, "", "", false},
		{"unicode", "Bash", `{"stdout":"` + strings.Repeat("a", 29999) + `�"}`, "output", strings.Repeat("a", 29999) + "�", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := "UNSENT\n雪"
			wantSize := int64(8)
			switch tc.name {
			case "child":
				block = "1\tSILVER_PLUME_429\n2\t"
				wantSize = 21
			case "search":
				block = tc.want
				wantSize = int64(len(block))
			case "empty":
				block = "(Bash completed with no output)"
				wantSize = 0
			case "shell":
				block = tc.want
				wantSize = 15
			}
			lines := fmt.Sprintf(`{"type":"assistant","uuid":"a","agentId":"child","cwd":"/repo","timestamp":"2026-10-01T10:00:00Z","message":{"content":[{"type":"tool_use","id":"tu","name":%q,"input":{"command":"echo TOOL_INPUT"}}]}}
{"type":"user","cwd":"/repo","timestamp":"2026-10-01T10:00:01Z","toolUseResult":%s,"message":{"content":[{"type":"tool_result","tool_use_id":"tu","is_error":%t,"content":%q}]}}`, tc.tool, tc.result, tc.failed, block)
			file := agents.HistoryFile{SessionID: "sess", Path: filepath.Join(t.TempDir(), "session.jsonl")}
			if err := os.WriteFile(file.Path, []byte(lines), 0600); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(readClaudeShapes(t, file, true), readClaudeShapes(t, file, false)) {
				t.Fatal("scan count differs")
			}
			var segs []agents.HistorySegment
			err := (Agent{}).ReadHistory(t.Context(), file, agents.HistoryReadOptions{}, func(s agents.HistorySegment) error { segs = append(segs, s); return nil })
			if err != nil || len(segs) != 1 {
				t.Fatalf("segments=%d err=%v", len(segs), err)
			}
			seg := segs[0]
			logs := seg.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords
			if len(logs) != 1 {
				t.Fatalf("logs=%d", len(logs))
			}
			a := logs[0].Attributes

			if tc.failed {
				wantSize = -1
			}
			if got := kvInt(a, "tool_result_size_bytes"); got != wantSize {
				t.Errorf("decoded size=%d want %d", got, wantSize)
			}
			if tc.key == "" {
				if seg.NativeTraces != nil {
					t.Error("unexpected output span")
				}
				return
			}
			if seg.NativeTraces == nil {
				t.Fatal("missing tool span")
			}
			rs := seg.NativeTraces.ResourceSpans[0]
			spans := rs.ScopeSpans[0].Spans
			if len(spans) != 1 || seg.RecordCount != 2 || rs.ScopeSpans[0].Scope.Name != "com.anthropic.claude_code.tracing" {
				t.Fatal("wrong trace shape")
			}
			sp := spans[0]
			if sp.Name != "claude_code.tool" || sp.EndTimeUnixNano != logs[0].TimeUnixNano || len(sp.TraceId) != 16 || len(sp.SpanId) != 8 || len(sp.Events) != 1 || sp.Events[0].Name != "tool.output" {
				t.Fatal("invalid tool span")
			}
			logName := tc.tool
			if strings.HasPrefix(logName, "mcp__") {
				logName = "mcp_tool"
			}
			if kvStr(a, "tool_name") != logName || kvStr(sp.Attributes, "tool_name") != logName {
				t.Error("tool name mismatch")
			}
			for _, k := range []string{"session.id", "agent_id", "tool_use_id"} {
				if kvStr(a, k) == "" || kvStr(a, k) != kvStr(sp.Attributes, k) {
					t.Errorf("unmatched %s", k)
				}
			}
			if tc.tool == "Bash" && kvStr(sp.Attributes, "full_command") != "echo TOOL_INPUT" {
				t.Error("missing shell command")
			}
			attrs := sp.Events[0].Attributes
			if len(attrs) != 1 || attrs[0].Key != tc.key || attrs[0].Value.GetStringValue() != tc.want {
				t.Fatalf("wrong %s, want %d bytes", tc.key, len(tc.want))
			}
			t.Logf("%s %s bytes=%d size=%d", tc.tool, tc.key, len(tc.want), wantSize)
			f := relay.NewContentFilter([]shape.Capturer{Agent{}})
			for _, tools := range []bool{true, false} {
				tr := proto.CloneOf(seg.NativeTraces)
				f.FilterTraces(tr, !tools, tools)
				wire, _ := proto.Marshal(tr)
				if tc.tool == "Bash" && (strings.Contains(string(wire), "full_command") != tools || strings.Contains(string(wire), "echo TOOL_INPUT") != tools) {
					t.Fatalf("full_command visibility must follow tool permission, tools=%t", tools)
				}
				if strings.Contains(string(wire), "UNSENT") || strings.Contains(string(wire), "tool.output") != tools || (!tools && strings.Contains(string(wire), "TOOL_INPUT")) {
					t.Fatalf("filtered output tools=%t", tools)
				}
			}
		})
	}
}

func TestHistoryClaudeResultScan(t *testing.T) {
	var rec claudeTranscriptLine
	rec.ToolUseResult.scanOnly = true
	if err := json.Unmarshal([]byte(`{"toolUseResult":{"stdout":"should not persist"}}`), &rec); err != nil || rec.ToolUseResult.size == 0 || len(rec.ToolUseResult.raw) != 0 {
		t.Fatalf("scan retained output or missed result: %v", err)
	}
}

func TestHistoryClaudeFileLimits(t *testing.T) {
	const marker = "\n\n[TRUNCATED - Content exceeds 60KB limit]"
	prefix := strings.Repeat("a", 61397)
	split := prefix + "🦉" + strings.Repeat("z", 42)
	for _, tc := range []struct {
		name, key, text, want string
		cut                   bool
	}{
		{"Read", "content", split, prefix + "�" + marker, true},
		{"Write", "content", split, prefix + "�" + marker, true},
		{"Edit", "diff", split, prefix + "�" + marker, true},
		{"Read", "content", strings.Repeat("a", 61440), strings.Repeat("a", 61440), false},
		{"Read", "content", strings.Repeat("a", 61441), strings.Repeat("a", 61398) + marker, true},
		{"Edit", "diff", strings.Repeat("b", 61441), strings.Repeat("b", 61398) + marker, true},
		{"Write", "content", strings.Repeat("é", 36002), strings.Repeat("é", 36002), false},
		{"Write", "content", strings.Repeat("🦉", 34001), strings.Repeat("🦉", 30699) + marker, true},
		{"WebFetch", "output", strings.Repeat("c", 61441), strings.Repeat("c", 61398) + marker, true},
		{"mcp__sample__test", "output", strings.Repeat("a", 61441), strings.Repeat("a", 61398) + marker, true},
	} {
		attrs := claudeOutputAttrs(tc.name, tc.key, tc.text)
		if kvStr(attrs, tc.key) != tc.want || kvBoolTrue(attrs, tc.key+"_truncated") != tc.cut {
			t.Errorf("%s: wrong preview or flag", tc.name)
		}
	}
}

func TestHistoryClaudeRejectedEditAndMixedResults(t *testing.T) {
	const lines = `{"type":"assistant","uuid":"a","message":{"content":[{"type":"tool_use","name":"Edit","id":"rejected"},{"type":"tool_use","name":"Bash","id":"a"},{"type":"tool_use","name":"Bash","id":"b"}]}}
{"type":"user","toolUseResult":"Error: File has not been read yet. Read it first before writing to it.","message":{"content":[{"type":"tool_result","tool_use_id":"rejected","is_error":true,"content":"<tool_use_error>File has not been read yet. Read it first before writing to it.</tool_use_error>"}]}}
{"type":"user","toolUseResult":{"stdout":"AMBIGUOUS"},"message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"a"},{"type":"tool_result","tool_use_id":"b","content":"b"}]}}`
	for _, scan := range []bool{true, false} {
		n := 0
		p := newClaudeHistoryParser("sess", func(s agents.HistorySegment) error {
			n += s.RecordCount
			if s.NativeTraces != nil || strings.Contains(s.NativeLogs.String(), "rejected") {
				t.Fatal("ambiguous or rejected result leaked")
			}
			return nil
		})
		p.scanOnly = scan
		for line := range strings.SplitSeq(lines, "\n") {
			if err := p.handleLine([]byte(line), ""); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.finish(); err != nil || n != 2 {
			t.Fatalf("scan=%t count=%d err=%v", scan, n, err)
		}
	}
}

func TestHistoryClaudeUnsupportedOutput(t *testing.T) {
	for _, tc := range []struct{ name, raw, block string }{
		{"mcp__a__b", `[{"type":"image","text":"private"}]`, ""},
		{"mcp__a__b", `[{"type":"text","text":"private"},{"type":"audio"}]`, ""},
		{"Read", "", "1\ttext\nnot a numbered line"},
		{"Read", "", "1\ttext\n7\tgap"},
		{"Read", `{"file":{"base64":"private"}}`, "private"},
		{"Bash", `{"isImage":true,"stdout":"private"}`, ""},
	} {
		r := claudeToolResult{raw: json.RawMessage(tc.raw), size: len(tc.raw)}
		if k, v := r.output(tc.name, &tc.block); k != "" || v != "" {
			t.Errorf("unexpected output for %s", tc.name)
		}
	}
}

func TestHistoryClaudeDeniedResult(t *testing.T) {
	for _, decision := range []string{"deny", "reject"} {
		t.Run(decision, func(t *testing.T) {
			testHistoryClaudeDeniedResult(t, decision)
		})
	}
}

func testHistoryClaudeDeniedResult(t *testing.T, decision string) {
	const lines = `{"type":"assistant","uuid":"a","message":{"content":[{"type":"tool_use","name":"Bash","id":"denied"}]}}
{"type":"user","permissionDecision":{"decision":"deny"},"toolUseResult":{"stdout":"UNSENT"},"message":{"content":[{"type":"tool_result","tool_use_id":"denied","content":"UNSENT"}]}}`
	var results int
	p := newClaudeHistoryParser("sess", func(s agents.HistorySegment) error {
		if s.NativeTraces != nil || strings.Contains(s.NativeLogs.String(), "UNSENT") {
			t.Fatal("denied output was sent")
		}
		for _, lr := range s.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords {
			if kvStr(lr.Attributes, "event.name") == "tool_result" {
				results++
				if kvBoolTrue(lr.Attributes, "success") || kvInt(lr.Attributes, "tool_result_size_bytes") != -1 {
					t.Fatal("denied result must fail without a size")
				}
			}
		}
		return nil
	})
	for line := range strings.SplitSeq(strings.Replace(lines, `"deny"`, fmt.Sprintf("%q", decision), 1), "\n") {
		if err := p.handleLine([]byte(line), ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.finish(); err != nil || results != 1 {
		t.Fatalf("results=%d err=%v", results, err)
	}
}

func TestHistoryClaudeEditErrorKeepsDecision(t *testing.T) {
	const unread = "File has not been read yet. Read it first before writing to it."
	const missing = "String to replace not found in file.\nString: ABSENT_119"
	for _, tc := range []struct {
		message, decision string
	}{
		{unread, ""},
		{missing, ""},
		{unread, "allow"},
		{missing, "allow"},
		{"User rejected tool use", "reject"},
	} {
		t.Run(tc.message+"/"+tc.decision, func(t *testing.T) {
			var permission string
			if tc.decision != "" {
				permission = fmt.Sprintf(`"permissionDecision":{"decision":%q,"source":"config"},`, tc.decision)
			}
			block := "<tool_use_error>" + tc.message + "</tool_use_error>"
			if tc.decision == "reject" {
				block = "Permission to use Edit has been denied"
			}
			lines := []string{
				`{"type":"assistant","uuid":"a","message":{"content":[{"type":"tool_use","id":"edit","name":"Edit","input":{"old_string":"ABSENT_119"}}]}}`,
				fmt.Sprintf(`{"type":"user",%s"toolUseResult":%q,"message":{"content":[{"type":"tool_result","tool_use_id":"edit","is_error":true,"content":%q}]}}`, permission, "Error: "+tc.message, block),
			}
			segs := readClaudeHistoryLines(t, "sess", lines)
			if tc.decision == "" {
				if len(segs) != 0 {
					t.Fatal("validation failure emitted a call or result")
				}
				next := append(lines, `{"type":"assistant","uuid":"b","message":{"usage":{"input_tokens":1}}}`)
				segments := readClaudeHistoryLines(t, "sess", next)
				if len(segments) != 1 || len(segmentRecords(segments[0])) != 1 {
					t.Fatal("expected only the next API request")
				}
				want := len(`{"old_string":"ABSENT_119"}`) + len(fmt.Sprintf("%q", block))
				if got := kvInt(segmentRecords(segments[0])[0].Attributes, semconv.TermaContextBreakdownToolsBytesKey); got != int64(want) {
					t.Errorf("Edit context bytes=%d want %d", got, want)
				}
				return
			}
			if len(segs) != 1 || segs[0].NativeTraces != nil {
				t.Fatal("expected Edit error records without output")
			}
			logs := segmentRecords(segs[0])
			decisions := recordsNamed(logs, "tool_decision")
			if len(decisions) != 1 || kvStr(decisions[0].Attributes, "decision") != tc.decision {
				t.Fatalf("missing or incorrect decision: %v", decisions)
			}
			results := recordsNamed(logs, "tool_result")
			if len(results) != 1 || kvBoolTrue(results[0].Attributes, "success") || kvInt(results[0].Attributes, "tool_result_size_bytes") != -1 {
				t.Fatal("expected one failed result without text")
			}
		})
	}
}

func TestHistoryClaudeMCPDecisionName(t *testing.T) {
	segs := readClaudeHistoryLines(t, "sess", []string{
		`{"type":"assistant","uuid":"a","message":{"content":[{"type":"tool_use","id":"m","name":"mcp__orchard__plume"}]}}`,
		`{"type":"user","permissionDecision":{"decision":"accept"},"toolUseResult":"ok","message":{"content":[{"type":"tool_result","tool_use_id":"m","content":"ok"}]}}`,
	})
	logs := segmentRecords(segs[0])
	for _, name := range []string{"tool_decision", "tool_result"} {
		records := recordsNamed(logs, name)
		if len(records) != 1 || kvStr(records[0].Attributes, "tool_name") != "mcp_tool" {
			t.Errorf("%s must use mcp_tool", name)
		}
	}
}

func TestHistoryClaudeChildBash(t *testing.T) {
	wide := "AAAAA🦉" + strings.Repeat("é", 12) + strings.Repeat("Ω", 2000) + "END"
	for _, tc := range []struct {
		agent, block, want string
	}{
		{"child", "BIRD_119", "BIRD_119"},
		{"child", wide, wide},
		{"", "BIRD_119", ""},
		{"child", "<persisted-output>\nOutput too large. Full output saved to /tmp/UNSENT\n</persisted-output>", ""},
		{"child", "(Bash completed with no output)", ""},
		{"child", "Command running in background with ID: UNSENT", ""},
		{"child", strings.Repeat("a", 30001), ""},
	} {
		segs := readClaudeHistoryLines(t, "sess", []string{
			fmt.Sprintf(`{"type":"assistant","uuid":"a","agentId":%q,"message":{"content":[{"type":"tool_use","id":"shell","name":"Bash"}]}}`, tc.agent),
			fmt.Sprintf(`{"type":"user","agentId":%q,"message":{"content":[{"type":"tool_result","tool_use_id":"shell","content":%q}]}}`, tc.agent, tc.block),
		})
		var outputs []string
		for _, rs := range segs[0].NativeTraces.GetResourceSpans() {
			for _, sp := range rs.ScopeSpans[0].Spans {
				for _, e := range sp.Events {
					outputs = append(outputs, kvStr(e.Attributes, "output"))
				}
			}
		}
		var want []string
		if tc.want != "" || tc.block == "(Bash completed with no output)" {
			want = []string{tc.want}
		}
		if !slices.Equal(outputs, want) {
			t.Errorf("block bytes=%d got %d parts, want %d bytes", len(tc.block), len(outputs), len(tc.want))
		}
	}
}
