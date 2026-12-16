package codex

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func BenchmarkOverlappingExec(b *testing.B) {
	for _, n := range []int{256, 1024, 4096} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			lines := make([][]byte, n)
			for i := range lines {
				lines[i] = []byte(fmt.Sprintf(`{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"w%d","input":"qa"}}`, i))
			}
			b.ReportAllocs()
			for b.Loop() {
				p := newCodexHistoryParser("s", false, false, func(agents.HistorySegment) error { return nil })
				p.cwd = workPath("repo")
				for _, line := range lines {
					if err := p.handleLine(line, 0); err != nil {
						b.Fatal(err)
					}
				}
				if len(p.pendingCalls) != n {
					b.Fatal("lost pending metadata")
				}
			}
		})
	}
}

func BenchmarkResultArray(b *testing.B) {
	for _, n := range []int{8192, 65536} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			call := []byte(`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"c","arguments":"{}"}}`)
			row := []byte(`{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":[` + strings.Repeat(`{"text":"x"},`, n-1) + `{"text":"x"}]}}`)
			b.ReportAllocs()
			for b.Loop() {
				p := newCodexHistoryParser("s", false, false, func(agents.HistorySegment) error { return nil })
				p.cwd = workPath("repo")
				if p.handleLine(call, 0) != nil || p.handleLine(row, 0) != nil || p.bytes.Snapshot("").ToolsBytes != int64(n+2) {
					b.Fatal("unexpected result accounting")
				}
			}
		})
	}
}
