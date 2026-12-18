package claude

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestHistoryClaudeMCPParametersAndResources(t *testing.T) {
	segs := readClaudeHistoryLines(t, "sess", []string{
		`{"type":"assistant","uuid":"a","message":{"content":[{"type":"tool_use","id":"m","name":"mcp__red__orchard__plume"}]}}`,
		`{"type":"user","permissionDecision":{"decision":"accept"},"toolUseResult":"ok","message":{"content":[{"type":"tool_result","tool_use_id":"m","content":"ok"}]}}`,
	})
	if len(segs) != 1 || len(segmentRecords(segs[0])) != 2 {
		t.Fatal("expected decision and result")
	}
	seg := segs[0]
	if seg.NativeLogs.ResourceLogs[0].Resource == seg.NativeTraces.ResourceSpans[0].Resource {
		t.Error("shared mutable resource")
	}
	filter := relay.NewContentFilter([]shape.Capturer{Agent{}})
	for _, tools := range []bool{true, false} {
		logs := proto.CloneOf(seg.NativeLogs)
		filter.FilterLogs(logs, !tools, tools)
		want := ""
		if tools {
			want = `{"mcp_server_name":"red","mcp_tool_name":"orchard__plume"}`
		}
		for _, lr := range logs.ResourceLogs[0].ScopeLogs[0].LogRecords {
			if got := kvStr(lr.Attributes, "tool_parameters"); got != want {
				t.Errorf("%s tools=%t parameters=%q", kvStr(lr.Attributes, "event.name"), tools, got)
			}
		}
	}
}

func TestHistoryClaudeSpanOnlyResource(t *testing.T) {
	p := newClaudeHistoryParser("sess", func(s agents.HistorySegment) error {
		if s.NativeLogs != nil || s.NativeTraces.ResourceSpans[0].Resource == nil {
			t.Error("unexpected resource shape")
		}
		return nil
	})
	p.segCount = 1
	p.segSpans = []*tracepb.Span{{Name: "claude_code.tool"}}
	if err := p.flushSegment(); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryClaudeEmptySpanBudget(t *testing.T) {
	large := strings.Repeat("A", claudeMaxSegmentResultBytes)
	for _, tc := range []struct{ name, raw string }{
		{"Read", `{"type":"image","file":{"base64":"` + large + `"}}`},
		{"Bash", `{"isImage":true,"stdout":"` + large + `"}`},
		{"mcp__orchard__plume", `[{"type":"image","data":"` + large + `"}]`},
	} {
		for _, scan := range []bool{true, false} {
			p := newClaudeHistoryParser("sess", func(s agents.HistorySegment) error {
				t.Errorf("%s scan=%t flushed empty span", tc.name, scan)
				return nil
			})
			p.scanOnly = scan
			for _, line := range []string{
				`{"type":"assistant","uuid":"a","message":{"content":[{"type":"tool_use","id":"m","name":"` + tc.name + `"}]}}`,
				`{"type":"user","toolUseResult":` + tc.raw + `,"message":{"content":[{"type":"tool_result","tool_use_id":"m","content":"image"}]}}`,
			} {
				if err := p.handleLine([]byte(line), ""); err != nil {
					t.Fatal(err)
				}
			}
			if p.segCount != 2 || p.segResultBytes != 0 || !scan && (len(p.segSpans) != 1 || len(p.segSpans[0].Events) != 0) {
				t.Errorf("%s scan=%t records=%d bytes=%d", tc.name, scan, p.segCount, p.segResultBytes)
			}
		}
	}
}
