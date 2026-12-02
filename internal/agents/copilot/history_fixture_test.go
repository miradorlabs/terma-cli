package copilot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const (
	fxSession = "11111111-1111-4111-8111-111111111111"
	fxOther   = "22222222-2222-4222-8222-222222222222"
	fxThird   = "33333333-3333-4333-8333-333333333333"
)

var fxBase = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

type fxJournal struct {
	lines []string
	n     int
}

type fxOpt func(map[string]any)

func fxAgent(id string) fxOpt { return func(m map[string]any) { m["agentId"] = id } }

func fxCheckpoint(m map[string]any) { m["checkpoint"] = true }

func (j *fxJournal) ev(typ string, data map[string]any, opts ...fxOpt) *fxJournal {
	j.n++
	m := map[string]any{"type": typ, "id": "ev-" + strconv.Itoa(j.n),
		"timestamp": fxBase.Add(time.Duration(j.n) * time.Second).Format(time.RFC3339Nano), "data": data}
	for _, o := range opts {
		o(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	j.lines = append(j.lines, string(b))
	return j
}

func (j *fxJournal) start(id, cwd string) *fxJournal {
	return j.ev("session.start", map[string]any{"sessionId": id, "copilotVersion": "1.0.118", "producer": "copilot-agent", "selectedModel": "claude-sonnet-4",
		"context": map[string]any{"cwd": cwd}})
}

func (j *fxJournal) git(cwd, repo, host string) *fxJournal {
	return j.ev("session.context_changed", map[string]any{"cwd": cwd, "gitRoot": cwd, "repository": repo, "hostType": "github", "repositoryHost": host, "branch": "main"})
}

func (j *fxJournal) user(inter, msgID, content string, extra ...map[string]any) *fxJournal {
	d := map[string]any{"content": content, "messageId": msgID, "interactionId": inter, "turnId": "0", "delivery": "idle"}
	for _, e := range extra {
		for k, v := range e {
			d[k] = v
		}
	}
	return j.ev("user.message", d)
}

func (j *fxJournal) turn(inter string, opts ...fxOpt) *fxJournal {
	return j.ev("assistant.turn_start", map[string]any{"turnId": "0", "interactionId": inter}, opts...)
}

func (j *fxJournal) usage(src string, seq int, apiCall, initiator string, in, out int64, opts ...fxOpt) *fxJournal {
	return j.ev("session.usage_record", map[string]any{"apiCallIdFromUsageId": true, "usage": map[string]any{
		"accounting": map[string]any{"sourceSessionId": src, "sequence": seq, "usageId": apiCall}, "model": "claude-sonnet-4", "initiator": initiator,
		"interactionType": "conversation-agent", "inputTokens": in, "outputTokens": out, "cacheReadTokens": 1, "cacheWriteTokens": 2, "duration": 40,
		"timeToFirstTokenMs": 12.5, "finishReason": "stop", "cost": 1.0}}, opts...)
}

func (j *fxJournal) reply(inter, origin, apiCall, content string, tools []map[string]any, opts ...fxOpt) *fxJournal {
	d := map[string]any{"messageId": "m-" + apiCall, "originatingMessageId": origin, "model": "claude-sonnet-4", "content": content,
		"interactionId": inter, "apiCallId": apiCall, "toolRequests": tools}
	if tools == nil {
		d["toolRequests"] = []any{}
	}
	return j.ev("assistant.message", d, opts...)
}

func (j *fxJournal) tool(id, name string, args any, complete map[string]any, opts ...fxOpt) *fxJournal {
	j.ev("tool.execution_start", map[string]any{"toolCallId": id, "toolName": name, "arguments": args}, opts...)
	if complete != nil {
		complete["toolCallId"] = id
		j.ev("tool.execution_complete", complete, opts...)
	}
	return j
}

func (j *fxJournal) text() string { return strings.Join(j.lines, "\n") + "\n" }

func fxHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	return home
}

func fxWrite(t *testing.T, home, id string, j *fxJournal, ws map[string]any) string {
	t.Helper()
	dir := filepath.Join(home, "session-state", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if j != nil {
		fxFile(t, filepath.Join(dir, copilotEventsName), j.text())
	}
	if ws != nil {
		lines := []string{}
		for _, k := range slices.Sorted(func(yield func(string) bool) {
			for k := range ws {
				if !yield(k) {
					return
				}
			}
		}) {
			b, _ := json.Marshal(ws[k])
			lines = append(lines, k+": "+string(b))
		}
		fxFile(t, filepath.Join(dir, copilotWorkspaceName), strings.Join(lines, "\n")+"\n")
	}
	return dir
}

func fxFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	old := fxBase.Add(time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func fxRead(t *testing.T, id string) ([]agents.HistorySegment, error) {
	t.Helper()
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(files, func(f agents.HistoryFile) bool { return f.SessionID == id })
	if i < 0 {
		t.Fatalf("session %s not discovered in %+v", id, files)
	}
	var counts, full []agents.HistorySegment
	err1 := Agent{}.ReadHistory(context.Background(), files[i], agents.HistoryReadOptions{}, func(s agents.HistorySegment) error {
		counts = append(counts, s)
		return nil
	})
	err2 := Agent{}.ReadHistory(context.Background(), files[i], agents.HistoryReadOptions{IncludeSupplemental: true}, func(s agents.HistorySegment) error {
		full = append(full, s)
		return nil
	})
	if (err1 == nil) != (err2 == nil) || len(counts) != len(full) {
		t.Fatalf("pass 1 (%d, %v) and pass 2 (%d, %v) disagree", len(counts), err1, len(full), err2)
	}
	for k := range full {
		n := 0
		if full[k].NativeTraces != nil {
			n += len(fxSpans(full[k]))
		}
		if full[k].SupplementalLogs != nil {
			n += len(fxLogs(full[k]))
		}
		if counts[k].RecordCount != full[k].RecordCount || n != full[k].RecordCount || counts[k].NativeTraces != nil {
			t.Fatalf("segment %d: pass 1 counted %d, pass 2 counted %d and carried %d", k, counts[k].RecordCount, full[k].RecordCount, n)
		}
	}
	return full, err2
}

func fxSpans(s agents.HistorySegment) []*tracepb.Span {
	var out []*tracepb.Span
	for _, rs := range s.NativeTraces.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			out = append(out, ss.GetSpans()...)
		}
	}
	return out
}

func fxLogs(s agents.HistorySegment) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, rl := range s.SupplementalLogs.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			out = append(out, sl.GetLogRecords()...)
		}
	}
	return out
}

func fxAll(segs []agents.HistorySegment) ([]*tracepb.Span, []*logspb.LogRecord) {
	var spans []*tracepb.Span
	var logs []*logspb.LogRecord
	for _, s := range segs {
		spans = append(spans, fxSpans(s)...)
		logs = append(logs, fxLogs(s)...)
	}
	return spans, logs
}

func fxAttr(kvs []*commonpb.KeyValue, key string) (*commonpb.AnyValue, bool) {
	for _, kv := range kvs {
		if kv.GetKey() == key {
			return kv.GetValue(), true
		}
	}
	return nil, false
}

func fxStr(kvs []*commonpb.KeyValue, key string) string {
	v, _ := fxAttr(kvs, key)
	return v.GetStringValue()
}

func fxNamed(spans []*tracepb.Span, prefix string) []*tracepb.Span {
	var out []*tracepb.Span
	for _, sp := range spans {
		if strings.HasPrefix(sp.GetName(), prefix) {
			out = append(out, sp)
		}
	}
	return out
}

func fxEvents(logs []*logspb.LogRecord, event string) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, lr := range logs {
		if lr.GetEventName() == event {
			out = append(out, lr)
		}
	}
	return out
}

func fxPaths(lr *logspb.LogRecord) []string {
	v, _ := fxAttr(lr.GetAttributes(), "terma.files.paths")
	var out []string
	for _, x := range v.GetArrayValue().GetValues() {
		out = append(out, x.GetStringValue())
	}
	return out
}
