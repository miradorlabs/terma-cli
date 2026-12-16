package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func resultCwd() string {
	if runtime.GOOS == "windows" {
		return "C:/work"
	}
	return "/work"
}

func resultUse(id, agent string) string {
	return fmt.Sprintf(`{"type":"assistant","sessionId":"s","cwd":%q,"agentId":%q,"requestId":%q,"message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":"cmd"}}]}}`, resultCwd(), agent, id, id)
}

func resultUser(id, agent, raw string) string {
	return fmt.Sprintf(`{"type":"user","sessionId":"s","cwd":%q,"agentId":%q,"toolUseResult":{"stdout":"hidden"},"message":{"content":[{"type":"image"},{"type":"tool_result","tool_use_id":%q,"content":%s}]}}`, resultCwd(), agent, id, raw)
}

func TestResultProjectionAndPairing(t *testing.T) {
	var outputs []string
	var sizes []int64
	p := newClaudeHistoryParser("s", func(s agents.HistorySegment) error {
		for _, rl := range s.NativeLogs.GetResourceLogs() {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					if kvStr(lr.Attributes, "event.name") == "tool_result" {
						outputs = append(outputs, kvStr(lr.Attributes, semconv.GenAIToolCallResultKey))
						sizes = append(sizes, kvInt(lr.Attributes, "tool_result_size_bytes"))
					}
				}
			}
		}
		return nil
	})
	const mixed = `[{"type":"text","text":" one "},{"type":"image","text":"skip"},{"type":"text","text":4},{"type":"thinking","text":"skip"},{"type":"text","text":""},false,{"text":"skip"},{"type":"text","text":"\ud83e\udd89\n"}]`
	lines := []string{
		resultUse("1", ""), resultUser("1", "", mixed),
		resultUse("2", ""), resultUser("2", "", `"\\u0000�"`),
		resultUse("3", "agent"), resultUser("3", "", `"bad"`),
		resultUse("4", ""), resultUser("4", "agent", `"bad"`),
		resultUse("5", ""), resultUse("5", ""), resultUser("5", "", `"bad"`),
		resultUser("6", "", `"orphan"`), resultUse("6", ""), resultUser("6", "", `"bad"`),
		resultUse("7", ""), resultUser("7", "", `"\udc00"`),
		resultUse("8", ""), resultUser("8", "", `{"text":"skip"}`),
		strings.Replace(resultUse("9", ""), `"id":"9"`, `"id":"8","id":"9"`, 1), resultUser("9", "", `"bad"`),
		resultUse("10", ""), resultUser("10", "", `"a","content":"b"`),
		resultUse("11", ""), strings.Replace(resultUser("11", "", `"bad"`), `"sessionId":"s"`, `"sessionId":"other"`, 1),
	}
	for _, line := range lines {
		if err := p.handleLine([]byte(line), ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.finish(); err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 10 || outputs[0] != " one \n🦉\n" || outputs[1] != `\u0000�` || sizes[0] != int64(len(mixed)) || strings.Join(outputs[2:], "") != "" {
		t.Fatal("wrong projection, pairing or raw size")
	}
}

func TestResultSubagentAndRepeatAcrossFiles(t *testing.T) {
	dir := t.TempDir()
	file := agents.HistoryFile{SessionID: "s", Path: filepath.Join(dir, "s.jsonl"), ExtraPaths: []string{filepath.Join(dir, "agent-x.jsonl")}}
	for i, path := range []string{file.Path, file.ExtraPaths[0]} {
		lines := []string{resultUse("a", ""), resultUser("a", "", `"first"`)}
		if i == 1 {
			lines = append(lines, resultUse("b", ""), resultUser("b", "", `"second"`))
		}
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	err := (Agent{}).ReadHistory(t.Context(), file, agents.HistoryReadOptions{}, func(s agents.HistorySegment) error {
		for _, rl := range s.NativeLogs.GetResourceLogs() {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					got = append(got, kvStr(lr.Attributes, semconv.GenAIToolCallResultKey))
				}
			}
		}
		return nil
	})
	if err != nil || strings.Join(got, ",") != "first,,second" {
		t.Fatal("session-local repeat or inherited agent")
	}
}

func TestResultSegmentBudget(t *testing.T) {
	const n = 1 << 20
	raw := `"` + strings.Repeat(`\n`, n) + `"`
	for _, scan := range []bool{false, true} {
		var counts []int
		p := newClaudeHistoryParser("s", func(s agents.HistorySegment) error {
			if s.FallbackBranch != "branch" {
				t.Error("lost branch")
			}
			counts = append(counts, s.RecordCount)
			return nil
		})
		p.scanOnly = scan
		for i := range 3 {
			id := fmt.Sprint(i)
			row := resultUser(id, "", raw)
			if i == 0 {
				row = strings.Replace(row, `"cwd"`, `"gitBranch":"branch","cwd"`, 1)
			}
			for _, line := range []string{resultUse(id, ""), row} {
				if err := p.handleLine([]byte(line), ""); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := p.finish(); err != nil || fmt.Sprint(counts) != "[2 1]" {
			t.Fatal("scan/full raw budget drift")
		}
	}
}

func FuzzResultText(f *testing.F) {
	f.Add("a", "b")
	f.Add(" 🦉", "\n")
	f.Fuzz(func(t *testing.T, a, b string) {
		raw, _ := json.Marshal([]map[string]string{{"type": "text", "text": a}, {"type": "image", "text": "skip"}, {"type": "text", "text": b}})
		if !utf8.ValidString(a) || !utf8.ValidString(b) {
			return
		}
		want := a + b
		if a != "" && b != "" {
			want = a + "\n" + b
		}
		if claudeResultText(raw) != want {
			t.Fatal("joined text mismatch")
		}
	})
}
