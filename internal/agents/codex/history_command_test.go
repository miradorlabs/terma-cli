package codex

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestMalformedCommandSelection(t *testing.T) {
	for _, fields := range []string{
		`"formatted_output":{},"aggregated_output":"ignored"`,
		`"aggregated_output":"ignored","formatted_output":[]`,
		`"formatted_output":"ignored","aggregated_output":123`,
		`"aggregated_output":false,"formatted_output":"ignored"`,
		`"formatted_output":{},"formatted_output":"ignored"`,
		`"status":"declined","duration":42`,
	} {
		malformed := commandRow("c", workPath("repo"), fields)
		for _, scan := range []bool{false, true} {
			p := newCodexHistoryParser("s", false, scan, func(agents.HistorySegment) error { return nil })
			p.cwd = workPath("repo")
			if err := p.handleLine([]byte(malformed), 0); err != nil || p.segCount != 0 || len(p.closedCalls) != 0 || p.bytes.Snapshot("").ToolsBytes != 0 {
				t.Fatal("standalone malformed item counted or closed")
			}
			const args = `{"cmd":"original"}`
			const failure = "Process exited with code 1"
			for i, row := range []string{outputCall("c", "exec_command", args), malformed, outputRow("c", jsonText(failure))} {
				line := fmt.Sprintf(`{"timestamp":"2026-12-01T00:00:0%dZ",`, i) + row[1:]
				if err := p.handleLine([]byte(line), 0); err != nil {
					t.Fatal(err)
				}
			}
			if p.segCount != 2 || len(p.closedCalls) != 1 || p.resultBytes != len(jsonText(failure)) {
				t.Fatal("paired result count or selected token changed")
			}
			if scan {
				continue
			}
			lr := p.segNative[1]
			if cxStr(lr.Attributes, "arguments") != args || cxInt(lr.Attributes, "duration_ms") != 2000 || cxBoolTrue(lr.Attributes, "success") || cxStr(lr.Attributes, "output") != "" || p.bytes.Snapshot("").ToolsBytes != int64(len(args)+len(failure)) {
				t.Fatal("paired metadata, failure status, text eligibility or byte accounting changed")
			}
		}
	}
}

func TestCommandConflictsBlockEcho(t *testing.T) {
	dir := workPath("repo")
	wrap := `{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"w","input":"qa"}}`
	echo := `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"w","output":"echo"}}`
	for _, name := range []string{"request_user_input", "wait_agent", "read_file", "write_stdin", "other"} {
		rows := []string{wrap, outputCall("c", name, "{}"), commandRow("c", dir, `"formatted_output":"ambiguous"`), echo, outputCall("t", "write_stdin", "{}"), outputRow("t", `"tail"`), outputCall("s", "other", "{}"), outputRow("s", `"kept"`)}
		got, counts := parseResults(t, rows, false)
		_, scan := parseResults(t, rows, true)
		if !slices.Equal(got, []string{"", "", "", "kept"}) || !slices.Equal(counts, scan) {
			t.Errorf("cross-kind echo or count drift for %s", name)
		}
	}
	for _, name := range []string{"exec_command", "shell", "shell_command"} {
		got, _ := parseResults(t, []string{outputCall("c", name, "{}"), commandRow("c", dir, `"formatted_output":"kept"`)}, false)
		if !slices.Equal(got, []string{"kept"}) {
			t.Errorf("lost matching %s result", name)
		}
	}
	var rows []string
	for i := range 1024 {
		rows = append(rows, strings.Replace(wrap, `"w"`, fmt.Sprintf(`"w%d"`, i), 1))
	}
	rows = append(rows, commandRow("c", dir, `"formatted_output":"kept"`))
	for i := range 1024 {
		rows = append(rows, strings.Replace(echo, `"w"`, fmt.Sprintf(`"w%d"`, i), 1))
	}
	got, counts := parseResults(t, rows, false)
	_, scan := parseResults(t, rows, true)
	if len(got) != 1025 || got[0] != "kept" || strings.Join(got[1:], "") != "" || !slices.Equal(counts, scan) {
		t.Fatal("overlapping wrappers changed unrelated data or echoed ambiguous results")
	}
}
