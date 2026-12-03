package pi

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func FuzzPiHistoryParse(f *testing.F) {
	f.Add(`{"type":"message","id":"u1","parentId":"u1","timestamp":"2026-11-27T15:34:36.000Z","message":{"role":"user","content":"p"}}`)
	f.Add(`{"type":"message","id":"a1","parentId":"u1","message":{"role":"assistant","content":[{"type":"toolCall","id":"c","name":"write","arguments":{"path":"file:///x%2fy"}}],"durationMs":1e308,"timestamp":-5,"usage":{"input":1e300,"cost":{"total":1e308}}}}` + "\n" +
		`{"type":"message","id":"t1","parentId":"a1","message":{"role":"toolResult","toolCallId":"c","toolName":"bash","isError":true,"durationMs":3,"content":"Command exited with code 99999999999999999999","structuredContent":{"exit_code":1e30}}}`)
	f.Add(`{"type":"compaction","id":"k","parentId":"k","fromHook":false,"tokensBefore":-1}` + "\n" + `{"type":"usage","id":"w","model":"\ud800"}`)
	f.Add(`{"type":"message","id":"t","message":{"role":"toolResult","toolCallId":"c","nestedCalls":{"calls":[{"id":"n","name":"edit","status":"ok","arguments":"x","durationMs":-1}]}}}`)
	f.Fuzz(func(t *testing.T, body string) {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		header := `{"type":"session","version":3,"id":"s1","timestamp":"2026-11-27T15:34:35.858Z","cwd":"/w"}`
		if err := os.WriteFile(path, []byte(header+"\n"+body), 0o600); err != nil {
			t.Fatal(err)
		}
		err := Agent{}.ReadHistory(context.Background(), agents.HistoryFile{Path: path, SessionID: "s1"}, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
			for _, m := range []proto.Message{seg.NativeTraces, seg.NativeLogs, seg.SupplementalLogs} {
				if _, err := proto.Marshal(m); err != nil {
					t.Fatalf("segment does not encode: %v", err)
				}
			}
			for _, rs := range seg.NativeTraces.GetResourceSpans() {
				for _, ss := range rs.ScopeSpans {
					for _, s := range ss.Spans {
						if s.EndTimeUnixNano < s.StartTimeUnixNano {
							t.Fatalf("span ends before it starts: %v", s)
						}
						checkAttrs(t, s.Attributes)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("a transcript of its own fails: %v", err)
		}
	})
}

func checkAttrs(t *testing.T, kvs []*commonpb.KeyValue) {
	for _, kv := range kvs {
		switch kv.Key {
		case "gen_ai.usage.total_cost":
			if _, ok := kv.Value.Value.(*commonpb.AnyValue_DoubleValue); !ok {
				t.Fatalf("total cost is not a double: %v", kv)
			}
		case "gen_ai.response.finish_reasons":
			if _, ok := kv.Value.Value.(*commonpb.AnyValue_StringValue); !ok {
				t.Fatalf("finish reasons is not a string: %v", kv)
			}
		case "gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens":
			if v := kv.Value.GetIntValue(); v < 0 {
				t.Fatalf("negative count: %v", kv)
			}
		}
	}
}

func FuzzPiResolvePath(f *testing.F) {
	for _, s := range []string{"a.txt", "@~/x", "file:///a%20b", "file://h/x", "~", "/a/../../b", "　x", "file:///%2F", "@", ""} {
		f.Add(s, "/home/user/work/repo")
	}
	f.Fuzz(func(t *testing.T, p, cwd string) {
		got := resolvePiPath(p, cwd, "/home/user")
		if got == "" {
			return
		}
		if !strings.HasPrefix(got, "/") || strings.ContainsRune(got, 0) || path.Clean(got) != got {
			t.Fatalf("resolvePiPath(%q, %q) = %q", p, cwd, got)
		}
	})
}

func TestPiHistoryCutsAtUTF16(t *testing.T) {
	s := strings.Repeat("a", 3) + "😀" + "b"
	for n, want := range map[int]string{3: "aaa", 4: "aaa", 5: "aaa😀", 99: s} {
		if got := cutUTF16(s, n); got != want {
			t.Errorf("cutUTF16(%d) = %q, want %q", n, got, want)
		}
	}
	if utf16Len(s) != 6 {
		t.Errorf("utf16Len = %d", utf16Len(s))
	}
	for in, want := range map[string]int64{"x\nCommand exited with code 3\n": 3, "Command exited with code 0": 0} {
		if got, ok := exitCodeOf(in); !ok || got != want {
			t.Errorf("exitCodeOf(%q) = %d %v", in, got, ok)
		}
	}
	for _, in := range []string{"xCommand exited with code 3", "Command exited with code 3 then", "Command exited with code 99999999999999999999", "Command exited with code -1"} {
		if _, ok := exitCodeOf(in); ok {
			t.Errorf("exitCodeOf(%q) took a code", in)
		}
	}
}
