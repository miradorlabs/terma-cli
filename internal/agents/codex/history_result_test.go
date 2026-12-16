package codex

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func outputCall(id, name, args string) string {
	return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call","call_id":%q,"name":%q,"arguments":%s}}`, id, name, jsonText(args))
}

func outputRow(id, raw string) string {
	return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call_output","call_id":%q,"output":%s}}`, id, raw)
}

func commandRow(id, dir, fields string) string {
	return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","command":["qa"],"id":%q,"cwd":%s,"exit_code":0,%s}}}`, id, jsonText(dir), fields)
}

func parseResults(t *testing.T, lines []string, scan bool) ([]string, []int) {
	t.Helper()
	var results []string
	var counts []int
	p := newCodexHistoryParser("s", false, scan, func(seg agents.HistorySegment) error {
		counts = append(counts, seg.RecordCount)
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					if cxStr(lr.Attributes, "event.name") == "codex.tool_result" {
						results = append(results, cxStr(lr.Attributes, "output"))
					}
				}
			}
		}
		return nil
	})
	p.cwd = workPath("repo")
	p.admitPath = func(_, path string, dir bool) bool { return dir && path == workPath("extra") }
	for _, line := range lines {
		if err := p.handleLine([]byte(line), 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.finish(); err != nil {
		t.Fatal(err)
	}
	return results, counts
}

func TestHistoricalOutputProjection(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`" {\"key\":1}"`, " {\"key\":1}"},
		{`"\ud83e\udd89\\udc00�"`, `🦉\udc00�`},
		{`[{"type":"input_text","text":" a "},{"type":"image","data":"no"},{"type":"output_text","text":"b"},{"text":"c"},{"type":"text","text":"\n"}]`, " a bc\n"},
		{`"\ud800"`, ""}, {`"\u0000"`, ""}, {"\"\xff\"", ""},
		{`{"text":"no"}`, ""}, {`[{"text":"a","other":"no"}]`, ""},
		{`[{"type":"image","text":"no"},{"type":"text","text":"a"}]`, ""},
		{`[{"text":"a"},42]`, ""}, {`[{"text":"a","text":"b"}]`, ""}, {`[{"text":2}]`, ""},
	} {
		got, _ := parseResults(t, []string{outputCall("c", "shell", "{}"), outputRow("c", tc.raw)}, false)
		if len(got) != 1 || got[0] != tc.want {
			t.Error("unexpected text projection")
		}
		if tc.want != "" && legacyOutputText(t, json.RawMessage(tc.raw)) != tc.want {
			t.Error("legacy prefix mismatch")
		}
	}
}

func TestHistoricalCommandSelection(t *testing.T) {
	for _, tc := range []struct{ fields, want string }{
		{`"formatted_output":"  ","aggregated_output":"second"`, "  "},
		{`"formatted_output":"","aggregated_output":"second"`, "second"},
		{`"formatted_output":null,"aggregated_output":null`, "Process exited with code 0"},
		{`"formatted_output":"\ud800","aggregated_output":"second"`, ""},
		{`"status":"declined","formatted_output":""`, ""},
		{`"formatted_output":"a","formatted_output":"b"`, ""},
	} {
		got, _ := parseResults(t, []string{commandRow("c", workPath("repo"), tc.fields), outputCall("c", "shell", "{}"), outputRow("c", `"late"`)}, false)
		if len(got) != 1 || got[0] != tc.want {
			t.Error("command selection or first observation changed")
		}
	}
}

func TestHistoricalOutputGuards(t *testing.T) {
	call := outputCall("c", "exec_command", "{}")
	out := outputRow("c", `"text"`)
	cmd := commandRow("x", workPath("other"), `"formatted_output":"text"`)
	trusted := commandRow("y", workPath("extra"), `"formatted_output":"text"`)
	foreign := func(line string) string {
		return strings.Replace(line, `"payload":{`, `"payload":{"thread_id":"foreign",`, 1)
	}
	wrapper := `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"w","name":"exec","input":"opaque"}}`
	echo := `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"w","output":[{"type":"input_text","text":"echo"}]}}`
	for _, tc := range []struct {
		name       string
		rows, want []string
	}{
		{"collision", []string{call, call, out}, []string{""}},
		{"orphan", []string{out, call, out}, nil},
		{"foreign-call", []string{foreign(call), out}, []string{""}},
		{"foreign-output", []string{call, foreign(out)}, []string{""}},
		{"foreign-command", []string{foreign(trusted)}, []string{""}},
		{"session", []string{call, strings.Replace(foreign(out), "thread_id", "session_id", 1)}, []string{""}},
		{"arguments", []string{outputCall("c", "shell", `{"cwd":"a","cwd":"."}`), out}, []string{""}},
		{"pending-workdir", []string{outputCall("y", "exec_command", `{"workdir":"other"}`), trusted}, []string{""}},
		{"refused-wrapper", []string{wrapper, cmd, echo}, []string{"", ""}},
		{"admitted-wrapper", []string{wrapper, trusted, echo}, []string{"text", "echo"}},
		{"multiple", []string{wrapper, strings.Replace(wrapper, `"w"`, `"v"`, 1), cmd, echo, strings.Replace(echo, `"w"`, `"v"`, 1)}, []string{"", "", ""}},
		{"unknown", []string{wrapper, echo}, []string{""}},
		{"bad-id", []string{strings.Replace(call, `"call_id":"c"`, `"call_id":"x","call_id":"c"`, 1), out}, []string{""}},
		{"cross-cwd", []string{call, out, fmt.Sprintf(`{"type":"turn_context","payload":{"cwd":%s}}`, jsonText(workPath("new"))), outputCall("w", "write_stdin", "{}"), outputRow("w", `"tail"`)}, []string{"text", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, full := parseResults(t, tc.rows, false)
			_, scan := parseResults(t, tc.rows, true)
			if !slices.Equal(got, tc.want) || !slices.Equal(full, scan) {
				t.Fatal("wrong withholding, pairing or segment shape")
			}
		})
	}
}

func TestHistoricalContinuationSequences(t *testing.T) {
	for n := range 256 {
		var rows, want []string
		linked, blocked := false, false
		for i := range 4 {
			id := fmt.Sprint(i)
			switch n >> (2 * i) & 3 {
			case 0:
				rows = append(rows, outputCall(id, "exec_command", "{}"), outputRow(id, `"ok"`))
				linked = !blocked
				want = append(want, "ok")
			case 1:
				rows = append(rows, outputCall(id, "write_stdin", `{"session_id":7}`), outputRow(id, `"tail"`))
				if !linked {
					blocked = true
				}
				want = append(want, map[bool]string{true: "tail"}[linked])
			case 2:
				rows = append(rows, commandRow(id, workPath("refused"), `"formatted_output":"denied"`))
				linked, blocked = false, true
				want = append(want, "")
			case 3:
				rows = append(rows, outputCall(id, "other", "{}"), outputRow(id, `"other"`))
				want = append(want, "other")
			}
		}
		got, _ := parseResults(t, rows, false)
		if !slices.Equal(got, want) {
			t.Fatalf("continuation transition %d", n)
		}
	}
}

func TestHistoricalOutputRawBudget(t *testing.T) {
	raw := `"` + strings.Repeat(`\n`, 1<<20) + `"`
	rows := []string{outputCall("a", "shell", "{}"), outputRow("a", raw), commandRow("b", workPath("other"), `"formatted_output":"","aggregated_output":`+raw), outputCall("c", "shell", "{}"), outputRow("c", `"ok"`)}
	for _, scan := range []bool{true, false} {
		_, counts := parseResults(t, rows, scan)
		if !slices.Equal(counts, []int{3, 1}) {
			t.Fatal("raw bytes or start count drift")
		}
	}
}

func FuzzHistoricalOutput(f *testing.F) {
	f.Add("a", "b")
	f.Add("🦉", "\x00")
	f.Fuzz(func(t *testing.T, a, b string) {
		if !utf8.ValidString(a) || !utf8.ValidString(b) || len(a)+len(b) > 65536 {
			return
		}
		raw := jsonText([]map[string]string{{"type": "input_text", "text": a}, {"text": b}})
		got, _ := parseResults(t, []string{outputCall("c", "shell", "{}"), outputRow("c", raw), outputRow("c", raw)}, false)
		want := a + b
		if strings.ContainsRune(want, 0) {
			want = ""
		}
		if len(got) != 1 || got[0] != want {
			t.Fatal("output mismatch")
		}
	})
}

func legacyOutputText(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		t.Fatal("unexpected legacy projection")
	}
	var out strings.Builder
	for _, part := range parts {
		out.WriteString(part.Text)
	}
	return out.String()
}
