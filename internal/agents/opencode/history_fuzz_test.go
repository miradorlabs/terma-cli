//go:build !windows

package opencode

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func FuzzOpenCodeHistoryReplay(f *testing.F) {
	f.Add([]byte(`{"role":"user","time":{"created":1}}`), []byte(`{"type":"text","text":"hi\xff"}`), []byte(`{"text":"x"}`), "user", []byte(`{"type":"tool","id":"c","name":"write","state":{"status":"completed","input":{"path":"a\xfe"},"content":[{"type":"text","text":"ok"}]}}`), int64(1))
	f.Add([]byte(`{"role":"assistant","parentID":"m1","path":{"cwd":"/r"},"time":{"created":5,"completed":9},"tokens":{"input":1}}`), []byte(`{"type":"tool","callID":"","tool":"apply_patch","state":{"status":"completed","metadata":{"files":[{"filePath":"~/x","movePath":"y/../z"}]},"time":{"start":-1,"end":1e300}}}`), []byte(`{"status":"completed","summary":"s"}`), "compaction", []byte(`{}`), int64(-5))
	f.Add([]byte(`{"role":"assistant","summary":true,"error":{"name":"E"}}`), []byte(`{"type":"compaction","auto":false}`), []byte(`{"location":{"directory":"/b"},"previous":{"location":{"directory":"/a"}}}`), "location-switched", []byte(`not json`), int64(9e18))
	f.Fuzz(func(t *testing.T, msg1, part1, msg2 []byte, kind2 string, part2 []byte, at int64) {
		dir := t.TempDir()
		path := filepath.Join(dir, "opencode.db")
		fx := newFixture(t, path, "PRAGMA synchronous=OFF", "PRAGMA journal_mode=MEMORY", "BEGIN", ddlV1, ddlV2a, ddlV2bExtra)
		fx.v1Session("ses_1", "", "/r", "T\xff", t0)
		fx.exec(`INSERT INTO message VALUES ('m1', 'ses_1', ?, ?, CAST(? AS TEXT))`, at, at, msg1)
		fx.exec(`INSERT INTO message VALUES ('m2', 'ses_1', ?, ?, CAST(? AS TEXT))`, t0+5, t0+5, msg1)
		fx.exec(`INSERT INTO part VALUES ('p1', 'm1', 'ses_1', ?, ?, CAST(? AS TEXT))`, at, at, part1)
		fx.exec(`INSERT INTO part VALUES ('p2', 'm2', 'ses_1', ?, ?, CAST(? AS TEXT))`, t0+5, t0+5, part1)
		fx.v2Session("ses_2", "", "/r", "T", t0, nil)
		fx.exec(`INSERT INTO session_message VALUES ('n1', 'ses_2', CAST(? AS TEXT), 1, ?, ?, CAST(? AS TEXT))`, []byte(kind2), at, at, msg2)
		fx.exec(`INSERT INTO session_message VALUES ('n2', 'ses_2', 'assistant', 2, ?, ?, CAST(? AS TEXT))`, t0+5, t0+5, msg2)
		fx.exec(`INSERT INTO session_part VALUES ('n2', 'ses_2', 0, 'tool', 'c', ?, ?, CAST(? AS TEXT))`, at, at, part2)
		fx.exec("COMMIT")
		fx.close()
		for _, id := range []string{"ses_1", "ses_2"} {
			file := agents.HistoryFile{SourceSystem: name, SessionID: id, Path: path}
			var pass1, pass2 []agents.HistorySegment
			if err := (Agent{}).ReadHistory(context.Background(), file, agents.HistoryReadOptions{}, func(s agents.HistorySegment) error {
				pass1 = append(pass1, s)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := (Agent{}).ReadHistory(context.Background(), file, agents.HistoryReadOptions{IncludeSupplemental: true}, func(s agents.HistorySegment) error {
				pass2 = append(pass2, s)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(pass1) != len(pass2) {
				t.Fatalf("%s: %d vs %d segments", id, len(pass1), len(pass2))
			}
			for i := range pass2 {
				if pass1[i].Cwd != pass2[i].Cwd || pass1[i].RecordCount != pass2[i].RecordCount || countRecords(pass2[i]) != pass2[i].RecordCount {
					t.Fatalf("%s segment %d: %q/%d vs %q/%d (holds %d)", id, i, pass1[i].Cwd, pass1[i].RecordCount, pass2[i].Cwd, pass2[i].RecordCount, countRecords(pass2[i]))
				}
				checkSegment(t, pass2[i])
			}
		}
	})
}

func checkSegment(t *testing.T, seg agents.HistorySegment) {
	t.Helper()
	for _, m := range []proto.Message{seg.NativeTraces, seg.NativeLogs, seg.SupplementalLogs} {
		if m == nil || !m.ProtoReflect().IsValid() {
			continue
		}
		if _, err := proto.Marshal(m); err != nil {
			t.Fatalf("marshal: %v", err)
		}
	}
	for _, rs := range seg.NativeTraces.GetResourceSpans() {
		for _, ss := range rs.ScopeSpans {
			for _, s := range ss.Spans {
				if bytes.Count(s.TraceId, []byte{0}) == len(s.TraceId) || bytes.Count(s.SpanId, []byte{0}) == len(s.SpanId) || s.StartTimeUnixNano == 0 || s.EndTimeUnixNano < s.StartTimeUnixNano {
					t.Fatalf("span %q: trace %x span %x times %d-%d", s.Name, s.TraceId, s.SpanId, s.StartTimeUnixNano, s.EndTimeUnixNano)
				}
			}
		}
	}
	for _, ld := range []*logspb.LogsData{seg.NativeLogs, seg.SupplementalLogs} {
		for _, rl := range ld.GetResourceLogs() {
			for _, sl := range rl.ScopeLogs {
				for _, l := range sl.LogRecords {
					if l.TimeUnixNano == 0 {
						t.Fatalf("log %v has no time", l.Attributes)
					}
				}
			}
		}
	}
}
