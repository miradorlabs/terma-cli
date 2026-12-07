package pi

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	hSID = "01a21dc3-977a-75f2-a72e-a3fe304e7ea0"
	hCwd = "/home/user/work/repo"
)

type histOut struct {
	segs    []agents.HistorySegment
	spans   []*tracepb.Span
	records []*logspb.LogRecord
	supp    []*logspb.LogRecord
}

func (o *histOut) span(name string) *tracepb.Span {
	for _, s := range o.spans {
		if s.Name == name {
			return s
		}
	}
	return nil
}

func (o *histOut) spansNamed(name string) []*tracepb.Span {
	var out []*tracepb.Span
	for _, s := range o.spans {
		if s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

func (o *histOut) recordsOf(event string) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, r := range o.records {
		if hAttr(r.Attributes, "event.name").GetStringValue() == event {
			out = append(out, r)
		}
	}
	return out
}

func (o *histOut) everything() string {
	var b strings.Builder
	for _, seg := range o.segs {
		for _, m := range []any{seg.NativeTraces, seg.NativeLogs, seg.SupplementalLogs} {
			data, _ := json.Marshal(m)
			b.Write(data)
		}
	}
	return b.String()
}

func hAttr(kvs []*commonpb.KeyValue, k string) *commonpb.AnyValue {
	for _, kv := range kvs {
		if kv.Key == k {
			return kv.Value
		}
	}
	return nil
}

func hWrite(t *testing.T, dir string, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, "2026-11-27T15-34-35-858Z_"+hSID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func hRead(t *testing.T, path, sid string, supplements bool) (*histOut, error) {
	t.Helper()
	out := &histOut{}
	err := Agent{}.ReadHistory(context.Background(), agents.HistoryFile{Path: path, SessionID: sid}, agents.HistoryReadOptions{IncludeSupplemental: supplements}, func(seg agents.HistorySegment) error {
		if seg.SourceSystem != name || seg.SessionID != sid {
			t.Errorf("segment names %s/%s", seg.SourceSystem, seg.SessionID)
		}
		out.segs = append(out.segs, seg)
		for _, rs := range seg.NativeTraces.GetResourceSpans() {
			for _, ss := range rs.ScopeSpans {
				if ss.Scope.Name != scope || ss.Scope.Version != "2" {
					t.Errorf("trace scope = %v", ss.Scope)
				}
				out.spans = append(out.spans, ss.Spans...)
			}
		}
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			for _, sl := range rl.ScopeLogs {
				out.records = append(out.records, sl.LogRecords...)
			}
		}
		for _, rl := range seg.SupplementalLogs.GetResourceLogs() {
			for _, sl := range rl.ScopeLogs {
				out.supp = append(out.supp, sl.LogRecords...)
			}
		}
		return nil
	})
	return out, err
}

func hHeader(extra string) string {
	return `{"type":"session","version":3,"id":"` + hSID + `","timestamp":"2026-11-27T15:34:35.858Z","cwd":"` + hCwd + `"` + extra + `}`
}

func TestPiHistoryWireMatchesTheExtension(t *testing.T) {
	big := strings.Repeat("x", 20000)
	failing := strings.Repeat("out\n", 6000) + "Command exited with code 7"
	path := hWrite(t, t.TempDir(),
		hHeader(""),
		`{"type":"model_change","id":"m1","parentId":null,"timestamp":"2026-11-27T15:34:35.932Z","provider":"fake","modelId":"m"}`,
		`{"type":"session_info","id":"n1","parentId":"m1","timestamp":"2026-11-27T15:34:35.940Z","name":"Named <run>"}`,
		`{"type":"message","id":"u1","parentId":"n1","timestamp":"2026-11-27T15:34:35.944Z","message":{"role":"user","content":[{"type":"text","text":"hi 😀"},{"type":"image","data":"SENTINEL-IMAGE"}]}}`,
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-11-27T15:34:35.983Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"SENTINEL-THINKING"},{"type":"text","text":"ok"},{"type":"toolCall","id":"c1","name":"write","arguments":{"path":"src/<a>.go","content":"`+big+`"}},{"type":"toolCall","id":"c2","name":"bash","arguments":{"command":"exit 7"}},{"type":"toolCall","id":"c3","name":"bash","arguments":{"command":"true"}}],"provider":"fake","model":"m","responseId":"r1","usage":{"input":100,"output":20,"cacheRead":30,"cacheWrite":5,"reasoning":2,"cost":{"total":0,"totalFromProvider":true}},"stopReason":"toolUse","timestamp":1795793675954.4,"durationMs":29.6,"thinkingLevel":"off"}}`,
		`{"type":"message","id":"t1","parentId":"a1","timestamp":"2026-11-27T15:34:35.989Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"write","content":[{"type":"text","text":"wrote"}],"isError":false,"durationMs":2,"timestamp":1795793675989}}`,
		`{"type":"message","id":"t2","parentId":"t1","timestamp":"2026-11-27T15:34:35.990Z","message":{"role":"toolResult","toolCallId":"c2","toolName":"bash","content":[{"type":"text","text":`+mustJSON(failing)+`}],"isError":true,"durationMs":3,"timestamp":1795793675990}}`,
		`{"type":"message","id":"t3","parentId":"t2","timestamp":"2026-11-27T15:34:35.991Z","message":{"role":"toolResult","toolCallId":"c3","toolName":"bash","content":[],"isError":false,"durationMs":1,"timestamp":1795793675991}}`,
		`{"type":"message","id":"x1","parentId":"t3","timestamp":"2026-11-27T15:34:35.992Z","message":{"role":"bashExecution","command":"SENTINEL-BANG","output":"SENTINEL-BANG-OUT"}}`,
		`{"type":"custom_message","id":"cm1","parentId":"x1","timestamp":"2026-11-27T15:34:36.000Z","customType":"note","content":"from an extension","display":true}`,
		`{"type":"message","id":"a2","parentId":"cm1","timestamp":"2026-11-27T15:34:36.100Z","message":{"role":"assistant","content":[],"provider":"fake","model":"m","usage":{"input":0,"output":0,"cost":{"total":0}},"stopReason":"error","errorMessage":"boom","timestamp":1795793676100}}`,
		`{"type":"compaction","id":"k1","parentId":"a2","timestamp":"2026-11-27T15:34:37.000Z","summary":"summary","firstKeptEntryId":"u1","tokensBefore":1234,"usage":{"input":10,"output":5,"cost":{"total":0.5}}}`,
		`{"type":"usage","id":"w1","parentId":"k1","timestamp":"2026-11-27T15:34:38.000Z","kind":"cache_warm","provider":"fake","model":"m2","usage":{"input":7,"cacheRead":3,"cost":{"total":0.25,"totalFromProvider":false}}}`,
	)
	out, err := hRead(t, path, hSID, true)
	if err != nil {
		t.Fatal(err)
	}
	if s := out.everything(); strings.Contains(s, "SENTINEL") {
		t.Fatalf("thinking, images or a user's shell command left: %s", s[strings.Index(s, "SENTINEL")-40:][:120])
	}
	traceID := hex.EncodeToString(out.spans[0].TraceId)
	if traceID != hex.EncodeToString(piTraceID(hSID)) || len(out.spans[0].TraceId) != 16 {
		t.Errorf("trace id = %s", traceID)
	}

	chat := out.span("chat m")
	if chat == nil || hex.EncodeToString(chat.SpanId) != hex.EncodeToString(piCallSpanID(hSID, "a1")) {
		t.Fatalf("chat span = %v", chat)
	}
	if chat.StartTimeUnixNano != 1795793675954_000000 || chat.EndTimeUnixNano != 1795793675984_000000 {
		t.Errorf("chat times = %d..%d, want the extension's ms rounding", chat.StartTimeUnixNano, chat.EndTimeUnixNano)
	}
	for k, want := range map[string]int64{"gen_ai.usage.input_tokens": 100, "gen_ai.usage.output_tokens": 20, "gen_ai.usage.cache_read.input_tokens": 30, "gen_ai.usage.cache_creation.input_tokens": 5, "gen_ai.usage.reasoning.output_tokens": 2, "pi.completion.length": 2} {
		if got := hAttr(chat.Attributes, k); got.GetIntValue() != want {
			t.Errorf("%s = %v, want %d", k, got, want)
		}
	}
	if v := hAttr(chat.Attributes, "gen_ai.usage.total_cost"); v == nil || v.GetValue().(*commonpb.AnyValue_DoubleValue) == nil {
		t.Errorf("a provider-billed cost of 0 = %v, want a double", v)
	}
	if v := hAttr(chat.Attributes, semconv.GenAIResponseFinishReasonsKey); v.GetStringValue() != "toolUse" {
		t.Errorf("finish reasons = %v, want a string", v)
	}
	if hAttr(chat.Attributes, "pi.turn.id").GetStringValue() != "u1" || hAttr(chat.Attributes, "pi.cost.from_provider").GetBoolValue() != true {
		t.Errorf("chat attrs = %v", chat.Attributes)
	}

	write := out.span("execute_tool write")
	q := hSID + ":a1:c1"
	if hAttr(write.Attributes, semconv.GenAIToolCallIDKey).GetStringValue() != q || hex.EncodeToString(write.SpanId) != hex.EncodeToString(piToolSpanID(q)) {
		t.Errorf("write ids = %v", write.Attributes)
	}
	if files := hAttr(write.Attributes, "pi.tool.files").GetArrayValue().GetValues(); len(files) != 1 || files[0].GetStringValue() != hCwd+"/src/<a>.go" {
		t.Errorf("a path past the argument cap = %v", files)
	}
	args := hAttr(write.Attributes, semconv.GenAIToolCallArgumentsKey).GetStringValue()
	if utf16Len(args) != maxToolContent || !strings.HasPrefix(args, `{"path":"src/<a>.go","content":"xxx`) {
		t.Errorf("arguments = %.60s (%d)", args, len(args))
	}
	if write.StartTimeUnixNano != 1795793675987_000000 || write.EndTimeUnixNano != 1795793675989_000000 {
		t.Errorf("tool times = %d..%d", write.StartTimeUnixNano, write.EndTimeUnixNano)
	}

	bash := out.spansNamed("execute_tool bash")
	if len(bash) != 2 || hAttr(bash[0].Attributes, "pi.tool.exit_code").GetIntValue() != 7 || hAttr(bash[0].Attributes, "pi.tool.outcome").GetStringValue() != "error" {
		t.Errorf("a failed command past the result cap = %v", bash)
	}
	if code := hAttr(bash[1].Attributes, "pi.tool.exit_code"); code == nil || code.GetIntValue() != 0 {
		t.Errorf("a command that succeeded has exit code %v, want 0", code)
	}
	if bash[0].Status.Code != tracepb.Status_STATUS_CODE_ERROR {
		t.Errorf("failed tool status = %v", bash[0].Status)
	}

	failed := out.spansNamed("chat m")[1]
	if hAttr(failed.Attributes, "gen_ai.usage.input_tokens") != nil || hAttr(failed.Attributes, "gen_ai.usage.total_cost") != nil {
		t.Errorf("a failed call keeps zero counts: %v", failed.Attributes)
	}
	if hAttr(failed.Attributes, "pi.error.message").GetStringValue() != "boom" || failed.Status.Code != tracepb.Status_STATUS_CODE_ERROR || hAttr(failed.Attributes, "pi.turn.id").GetStringValue() != "u1" {
		t.Errorf("failed chat = %v", failed)
	}

	compaction := out.span("chat m")
	for _, s := range out.spans {
		if hAttr(s.Attributes, "pi.call.kind").GetStringValue() == "compaction" {
			compaction = s
		}
	}
	if compaction.Name != "chat m" || hAttr(compaction.Attributes, "pi.compaction.tokens_before").GetIntValue() != 1234 || hAttr(compaction.Attributes, "pi.turn.id") != nil {
		t.Errorf("compaction = %v", compaction)
	}
	spend := out.span("chat m2")
	if spend == nil || hAttr(spend.Attributes, "pi.call.kind").GetStringValue() != "cache_warm" || hAttr(spend.Attributes, "gen_ai.usage.cache_read.input_tokens").GetIntValue() != 3 {
		t.Errorf("usage = %v", spend)
	}

	prompt := out.recordsOf("pi.user_prompt")
	if len(prompt) != 1 || prompt[0].Body.GetStringValue() != "hi 😀" || hAttr(prompt[0].Attributes, "pi.prompt.length").GetIntValue() != 5 || prompt[0].TimeUnixNano != 1795793675944_000000 {
		t.Errorf("prompt = %v", prompt)
	}
	if prompt[0].SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_INFO || prompt[0].EventName != "" || hex.EncodeToString(prompt[0].TraceId) != traceID {
		t.Errorf("prompt record = %v", prompt[0])
	}
	if c := out.recordsOf("pi.custom_message"); len(c) != 1 || hAttr(c[0].Attributes, "pi.turn.id").GetStringValue() != "u1" {
		t.Errorf("custom message = %v", c)
	}
	if n := out.recordsOf("pi.session.title"); len(n) != 1 || n[0].Body.GetStringValue() != "Named <run>" {
		t.Errorf("title = %v", n)
	}

	var touches []*logspb.LogRecord
	for _, r := range out.supp {
		if r.EventName == semconv.TermaFilesTouchedEvent {
			touches = append(touches, r)
		}
	}
	if len(touches) != 1 || hAttr(touches[0].Attributes, semconv.GenAIToolCallIDKey).GetStringValue() != q {
		t.Errorf("file touches = %v", touches)
	}
	rs := out.segs[0].NativeTraces.ResourceSpans[0].Resource.Attributes
	if hAttr(rs, semconv.ServiceNameKey).GetStringValue() != "pi" || hAttr(rs, "telemetry.sdk.name").GetStringValue() != "terma-pi" || !hAttr(rs, semconv.TermaSessionHistoricalKey).GetBoolValue() {
		t.Errorf("resource = %v", rs)
	}
	if out.segs[0].Cwd != hCwd {
		t.Errorf("cwd = %q", out.segs[0].Cwd)
	}

	without, _ := hRead(t, path, hSID, false)
	if len(without.supp) != 0 {
		t.Errorf("file touches without supplements: %v", without.supp)
	}
}

func mustJSON(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

func TestPiHistoryBranchesNestedCallsAndMCP(t *testing.T) {
	path := hWrite(t, t.TempDir(),
		hHeader(""),
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-11-27T15:34:36.000Z","message":{"role":"user","content":"first"}}`,
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-11-27T15:34:36.100Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"codemode","arguments":{"code":"x"}}],"provider":"fake","model":"m","stopReason":"toolUse","timestamp":1795793676100}}`,
		`{"type":"message","id":"t1","parentId":"a1","timestamp":"2026-11-27T15:34:36.300Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"codemode","content":"done","isError":false,"durationMs":100,"timestamp":1795793676300,"nestedCalls":{"calls":[{"id":"c1/1","name":"write","status":"ok","arguments":{"path":"/abs/n.txt"},"durationMs":10},{"id":"c1/2","name":"bash","status":"error","arguments":{"command":"false"},"durationMs":5,"error":"oops\nCommand exited with code 1"},{"id":"c1/3","name":"read","status":"unfinished"}],"complete":false}}}`,
		`{"type":"message","id":"u2","parentId":null,"timestamp":"2026-11-27T15:34:40.000Z","message":{"role":"user","content":"branch"}}`,
		`{"type":"message","id":"a2","parentId":"u2","timestamp":"2026-11-27T15:34:40.100Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"mcp__srv__tool","arguments":{}}],"provider":"fake","model":"m","stopReason":"toolUse","timestamp":1795793680100}}`,
		`{"type":"message","id":"t2","parentId":"a2","timestamp":"2026-11-27T15:34:40.200Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"mcp__srv__tool","content":"r","details":{"server":"srv","tool":"tool"},"isError":true,"timestamp":1795793680200}}`,
		`{"type":"message","id":"t9","parentId":"zz","timestamp":"2026-11-27T15:34:40.300Z","message":{"role":"toolResult","toolCallId":"orphan","toolName":"read","content":"r","isError":false}}`,
	)
	out, err := hRead(t, path, hSID, true)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(out.spansNamed("chat m")); n != 2 {
		t.Errorf("both branches' calls: got %d", n)
	}
	nw := out.span("execute_tool write")
	if nw == nil || hAttr(nw.Attributes, semconv.GenAIToolCallIDKey).GetStringValue() != hSID+":a1:c1/1" || hAttr(nw.Attributes, "pi.turn.id").GetStringValue() != "u1" {
		t.Fatalf("nested write = %v", nw)
	}
	if nw.StartTimeUnixNano != 1795793676290_000000 {
		t.Errorf("nested start = %d", nw.StartTimeUnixNano)
	}
	nb := out.span("execute_tool bash")
	if hAttr(nb.Attributes, "pi.tool.exit_code").GetIntValue() != 1 || hAttr(nb.Attributes, semconv.GenAIToolCallResultKey).GetStringValue() == "" {
		t.Errorf("nested bash = %v", nb.Attributes)
	}
	if out.span("execute_tool read") != nil {
		t.Errorf("an unfinished nested call or an orphan result was sent")
	}
	if len(out.supp) != 1 || hAttr(out.supp[0].Attributes, semconv.GenAIToolCallIDKey).GetStringValue() != hSID+":a1:c1/1" {
		t.Errorf("nested touch = %v", out.supp)
	}
	mcp := out.span("execute_tool mcp__srv__tool")
	if hAttr(mcp.Attributes, "pi.mcp.server").GetStringValue() != "srv" || hAttr(mcp.Attributes, "pi.tool.outcome").GetStringValue() != "not_run" || hAttr(mcp.Attributes, "pi.turn.id").GetStringValue() != "u2" {
		t.Errorf("mcp = %v", mcp.Attributes)
	}
}

func TestPiHistoryForkSendsOnlyItsOwnEntries(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.jsonl")
	srcLines := []string{
		`{"type":"session","version":3,"id":"src-1","timestamp":"2026-11-27T15:00:00.000Z","cwd":"` + hCwd + `"}`,
		`{"type":"message","id":"u0","parentId":null,"timestamp":"2026-11-27T15:00:01.000Z","message":{"role":"user","content":"COPIED-PROMPT"}}`,
		`{"type":"message","id":"a0","parentId":"u0","timestamp":"2026-11-27T15:00:02.000Z","message":{"role":"assistant","content":[{"type":"text","text":"COPIED-REPLY"},{"type":"toolCall","id":"c0","name":"read","arguments":{"path":"COPIED-ARGS"}}],"provider":"fake","model":"m","stopReason":"toolUse","timestamp":1795791602000}}`,
		`{"type":"session_info","id":"s0","parentId":"a0","timestamp":"2026-11-27T16:00:00.000Z","name":"COPIED-TITLE"}`,
		``,
	}
	if err := os.WriteFile(src, []byte(strings.Join(srcLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fork := func(parent string, extra ...string) string {
		lines := append([]string{hHeader(`,"parentSession":` + mustJSON(parent)), srcLines[1], srcLines[2], srcLines[3]}, extra...)
		return hWrite(t, t.TempDir(), lines...)
	}
	own := []string{
		`{"type":"session_info","id":"s1","parentId":"s0","timestamp":"2026-11-27T15:34:35.858Z","name":"Fork name"}`,
		`{"type":"message","id":"t0","parentId":"s1","timestamp":"2026-11-27T15:34:36.000Z","message":{"role":"toolResult","toolCallId":"c0","toolName":"read","content":"late","isError":false,"timestamp":1795793676000}}`,
		`{"type":"message","id":"u1","parentId":"t0","timestamp":"2026-11-27T15:34:37.000Z","message":{"role":"user","content":"own prompt"}}`,
		`{"type":"message","id":"u2","parentId":"u1","timestamp":"2026-11-27T15:30:00.000Z","message":{"role":"user","content":"CLOCK-STEPPED-BACK"}}`,
		`not json`,
	}
	out, err := hRead(t, fork(src, own...), hSID, true)
	if err != nil {
		t.Fatal(err)
	}
	if s := out.everything(); strings.Contains(s, "COPIED") || strings.Contains(s, "CLOCK-STEPPED-BACK") {
		t.Errorf("a fork sent what it copied: %s", s)
	}
	if n := out.recordsOf("pi.session.title"); len(n) != 1 || n[0].Body.GetStringValue() != "Fork name" {
		t.Errorf("the fork's own name, set in its header's millisecond = %v", n)
	}
	if p := out.recordsOf("pi.user_prompt"); len(p) != 1 || hAttr(p[0].Attributes, "pi.session.forked_from.id").GetStringValue() != "src-1" {
		t.Errorf("prompts = %v", p)
	}
	if tool := out.span("execute_tool read"); tool == nil || hAttr(tool.Attributes, "pi.call.id").GetStringValue() != "a0" {
		t.Errorf("a result of a copied call = %v", tool)
	}

	damaged := filepath.Join(dir, "damaged.jsonl")
	_ = os.WriteFile(damaged, []byte(srcLines[0]+"\n{broken\n"), 0o600)
	link := filepath.Join(dir, "link.jsonl")
	_ = os.Symlink(src, link)
	headless := filepath.Join(dir, "headless.jsonl")
	_ = os.WriteFile(headless, []byte(srcLines[1]+"\n"), 0o600)
	nonObject := filepath.Join(dir, "non-object.jsonl")
	_ = os.WriteFile(nonObject, []byte(srcLines[0]+"\nnull\n"+srcLines[3]+"\n"), 0o600)
	numericID := filepath.Join(dir, "numeric-id.jsonl")
	_ = os.WriteFile(numericID, []byte(srcLines[0]+"\n"+strings.Replace(srcLines[3], `"id":"s0"`, `"id":7`, 1)+"\n"), 0o600)
	nullID := filepath.Join(dir, "null-id.jsonl")
	_ = os.WriteFile(nullID, []byte(srcLines[0]+"\n"+strings.Replace(srcLines[3], `"id":"s0"`, `"id":null`, 1)+"\n"), 0o600)
	for name, parent := range map[string]string{"deleted": filepath.Join(dir, "gone.jsonl"), "relative": "source.jsonl", "damaged": damaged, "symlink": link, "headless": headless, "folder": dir, "non-object line": nonObject, "numeric id": numericID, "null id": nullID} {
		t.Run(name, func(t *testing.T) {
			out, err := hRead(t, fork(parent, own...), hSID, true)
			if !errors.Is(err, errUnverifiedFork) || errors.Is(err, fs.ErrNotExist) {
				t.Errorf("err = %v, want errUnverifiedFork and not ErrNotExist", err)
			}
			if len(out.segs) != 0 {
				t.Errorf("%d segments emitted before the refusal", len(out.segs))
			}
		})
	}
	noTime := hWrite(t, t.TempDir(), `{"type":"session","version":3,"id":"`+hSID+`","cwd":"`+hCwd+`","parentSession":`+mustJSON(src)+`}`)
	if _, err := hRead(t, noTime, hSID, true); !errors.Is(err, errUnverifiedFork) {
		t.Errorf("a fork with no header time: %v", err)
	}
	for _, parent := range []string{`{"path":"x"}`, `null`} {
		bad := hWrite(t, t.TempDir(), `{"type":"session","version":3,"id":"`+hSID+`","timestamp":"2026-11-27T15:34:35.858Z","cwd":"`+hCwd+`","parentSession":`+parent+`}`, srcLines[1])
		if out, err := hRead(t, bad, hSID, true); !errors.Is(err, errBadHeader) || len(out.segs) != 0 {
			t.Errorf("a header whose parentSession is %s: %v, %d segments", parent, err, len(out.segs))
		}
	}
}

func TestPiHistoryOldMalformedAndOversizedTranscripts(t *testing.T) {
	huge := `{"type":"message","id":"big","parentId":null,"message":{"role":"user","content":"` + strings.Repeat("a", maxLine) + `"}}`
	path := hWrite(t, t.TempDir(),
		`{"type":"session","id":"`+hSID+`","timestamp":"2026-11-27T15:34:35.858Z","cwd":""}`,
		`{"type":"message","timestamp":"2026-11-27T15:34:36.000Z","message":{"role":"user","content":"v1 entry without an id"}}`,
		`{"type":"message","id":"u1",`,
		huge,
		`{"type":"message","id":"u2","parentId":null,"message":{"role":"user","content":{"weird":true}}}`,
		`{"type":"message","id":"a1","parentId":"u2","timestamp":"2026-11-27T15:34:37.000Z","message":{"role":"assistant","content":[{"type":"text","text":"old"}],"provider":"fake","model":"m","usage":{"input":-5,"output":3,"cost":{"total":"free"}},"stopReason":"stop","durationMs":-10,"timestamp":1795793677000}}`,
	)
	out, err := hRead(t, path, hSID, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.recordsOf("pi.user_prompt")) != 1 || len(out.spans) != 1 {
		t.Fatalf("records %d, spans %d", len(out.records), len(out.spans))
	}
	chat := out.spans[0]
	if hAttr(chat.Attributes, "gen_ai.usage.input_tokens") != nil || hAttr(chat.Attributes, "gen_ai.usage.output_tokens").GetIntValue() != 3 || chat.EndTimeUnixNano != chat.StartTimeUnixNano {
		t.Errorf("chat = %v", chat)
	}
	if prompt := out.recordsOf("pi.user_prompt")[0]; prompt.TimeUnixNano != 1795793675858_000000 {
		t.Errorf("an undated entry takes the header's time: %d", prompt.TimeUnixNano)
	}
	if out.segs[0].Cwd != "" {
		t.Errorf("cwd = %q", out.segs[0].Cwd)
	}
	if _, err := hRead(t, path, "another-session", true); !errors.Is(err, errSessionChanged) {
		t.Errorf("a file naming another session: %v", err)
	}
}

func TestPiHistoryFlushesInSegments(t *testing.T) {
	lines := []string{hHeader("")}
	for i := range 600 {
		lines = append(lines, `{"type":"message","id":"u`+strconv.Itoa(i)+`","parentId":null,"timestamp":"2026-11-27T15:34:36.000Z","message":{"role":"user","content":"p"}}`)
	}
	out, err := hRead(t, hWrite(t, t.TempDir(), lines...), hSID, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.segs) != 3 || out.segs[0].RecordCount != maxSegRecords || len(out.records) != 600 {
		t.Errorf("segments %d, first %d, records %d", len(out.segs), out.segs[0].RecordCount, len(out.records))
	}
}

func TestPiHistoryContentPolicy(t *testing.T) {
	path := hWrite(t, t.TempDir(),
		hHeader(""),
		`{"type":"session_info","id":"n1","parentId":null,"timestamp":"2026-11-27T15:34:35.900Z","name":"SECRET-TITLE"}`,
		`{"type":"message","id":"u1","parentId":"n1","timestamp":"2026-11-27T15:34:36.000Z","message":{"role":"user","content":"SECRET-PROMPT"}}`,
		`{"type":"custom_message","id":"cm","parentId":"u1","timestamp":"2026-11-27T15:34:36.050Z","content":"SECRET-CUSTOM"}`,
		`{"type":"message","id":"a1","parentId":"cm","timestamp":"2026-11-27T15:34:36.100Z","message":{"role":"assistant","content":[{"type":"text","text":"SECRET-REPLY"},{"type":"toolCall","id":"c1","name":"edit","arguments":{"path":"SECRET-PATH.go"}}],"provider":"fake","model":"m","stopReason":"toolUse","timestamp":1795793676100}}`,
		`{"type":"message","id":"t1","parentId":"a1","timestamp":"2026-11-27T15:34:36.200Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"edit","content":"SECRET-RESULT","isError":false,"timestamp":1795793676200}}`,
		`{"type":"message","id":"a2","parentId":"t1","timestamp":"2026-11-27T15:34:36.300Z","message":{"role":"assistant","content":[],"provider":"fake","model":"m","stopReason":"error","errorMessage":"SECRET-ERROR","timestamp":1795793676300}}`,
		`{"type":"compaction","id":"k1","parentId":"a2","timestamp":"2026-11-27T15:34:37.000Z","summary":"SECRET-SUMMARY","tokensBefore":5}`,
	)
	filter := relay.NewContentFilter([]shape.Capturer{Agent{}})
	for _, tc := range []struct {
		prompts, tools bool
		kept, gone     []string
	}{
		{true, true, []string{"SECRET-TITLE", "SECRET-PROMPT", "SECRET-CUSTOM", "SECRET-REPLY", "SECRET-PATH", "SECRET-RESULT", "SECRET-ERROR", "SECRET-SUMMARY"}, nil},
		{true, false, []string{"SECRET-TITLE", "SECRET-PROMPT", "SECRET-REPLY"}, []string{"SECRET-CUSTOM", "SECRET-PATH", "SECRET-RESULT", "SECRET-ERROR", "SECRET-SUMMARY"}},
		{false, true, []string{"SECRET-PATH", "SECRET-RESULT"}, []string{"SECRET-TITLE", "SECRET-PROMPT", "SECRET-CUSTOM", "SECRET-REPLY", "SECRET-ERROR", "SECRET-SUMMARY"}},
		{false, false, nil, []string{"SECRET"}},
	} {
		out, err := hRead(t, path, hSID, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, seg := range out.segs {
			filter.FilterTraces(seg.NativeTraces, tc.prompts, tc.tools)
			filter.FilterLogs(seg.NativeLogs, tc.prompts, tc.tools)
		}
		s := out.everything()
		for _, k := range tc.kept {
			if !strings.Contains(s, k) {
				t.Errorf("prompts=%v tools=%v: %s withheld", tc.prompts, tc.tools, k)
			}
		}
		for _, g := range tc.gone {
			if strings.Contains(s, g) {
				t.Errorf("prompts=%v tools=%v: %s left", tc.prompts, tc.tools, g)
			}
		}
	}
}

func TestPiResolvePathMatchesPi(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "resolve_paths.json"))
	if err != nil {
		t.Fatal(err)
	}
	var oracle struct {
		Cwd, Home string
		Cases     []struct{ Input, Resolved string }
	}
	if err := json.Unmarshal(data, &oracle); err != nil {
		t.Fatal(err)
	}
	for _, c := range oracle.Cases {
		if got := resolvePiPath(c.Input, oracle.Cwd, oracle.Home); got != c.Resolved {
			t.Errorf("resolvePiPath(%q) = %q, want %q", c.Input, got, c.Resolved)
		}
	}
	for in, want := range map[string]string{
		"file:///a%2fb":             "",
		"file:///a%2Fb":             "",
		"file://host/a":             "",
		"file://localhost/a/b":      "/a/b",
		"file:///a%00b":             "",
		"file:///%zz":               "",
		"a\x00b":                    "",
		"file:///home/x/../y.txt?q": "/home/y.txt",
	} {
		if got := resolvePiPath(in, oracle.Cwd, oracle.Home); got != want {
			t.Errorf("resolvePiPath(%q) = %q, want %q", in, got, want)
		}
	}
	if got := resolvePiPath("rel.txt", "", oracle.Home); got != "" {
		t.Errorf("a relative path with no cwd = %q", got)
	}
	if got := resolvePiPath("rel.txt", "work", oracle.Home); got != "" {
		t.Errorf("a relative path with a relative cwd = %q", got)
	}
	if got := filesOfPiTool("bash", "/x", oracle.Cwd, oracle.Home); got != "" {
		t.Errorf("bash has no file: %q", got)
	}
}

func TestPiDiscoverHistory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Pi is not set up on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("PI_CONFIG_DIR", "")
	t.Setenv("XDG_DATA_HOME", "")
	piLine := `{"type":"model_change","id":"m1","parentId":null,"provider":"p","modelId":"m"}`
	ompLine := `{"type":"model_change","id":"m1","parentId":null,"model":"p/m"}`
	put := func(path, id string, lines ...string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		content := `{"type":"session","version":3,"id":"` + id + `","timestamp":"2026-11-27T15:00:00Z","cwd":"/w"}` + "\n" + strings.Join(lines, "\n") + "\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	sessions := filepath.Join(home, ".pi", "agent", "sessions")
	put(filepath.Join(sessions, "--w--", "2026-11-27T15-00-00-000Z_pi-1.jsonl"), "pi-1", piLine)
	put(filepath.Join(sessions, "--w--", "2026-11-27T15-00-00-000Z_hdr-only.jsonl"), "hdr-only")
	put(filepath.Join(sessions, "--w--", "2026-11-27T15-00-00-000Z_omp-1.jsonl"), "omp-1", ompLine)
	put(filepath.Join(sessions, "--w--", "2026-11-27T15-00-00-000Z_both.jsonl"), "both", ompLine, piLine)
	put(filepath.Join(sessions, "--w--", "2026-11-27T15-00-00-000Z_late.jsonl"), "late", piLine, ompLine)
	put(filepath.Join(sessions, "--w--", "bad id.jsonl"), "bad id", piLine)
	locked := put(filepath.Join(sessions, "--w--", "2026-11-27T15-00-00-000Z_locked.jsonl"), "locked", piLine)
	_ = os.Chmod(locked, 0)
	put(filepath.Join(home, ".omp", "agent", "sessions", "--w--", "2026-11-27T15-00-00-000Z_stale-pi.jsonl"), "stale-pi", piLine)
	settingsDir := filepath.Join(home, "custom")
	put(filepath.Join(settingsDir, "2026-11-27T15-00-00-000Z_set-1.jsonl"), "set-1")
	settings := filepath.Join(home, ".pi", "agent", "settings.json")
	_ = os.WriteFile(settings, []byte(`{"sessionDir":"~/custom"}`), 0o600)

	ids := func() map[string]agents.HistoryFile {
		t.Helper()
		files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]agents.HistoryFile{}
		for _, f := range files {
			if f.SourceSystem != "pi" {
				t.Errorf("source = %q", f.SourceSystem)
			}
			out[f.SessionID] = f
		}
		return out
	}
	got := ids()
	want := []string{"pi-1", "hdr-only", "set-1", "late"}
	if os.Geteuid() != 0 {
		want = append(want, "locked")
	}
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, slices.Sorted(slices.Values(want))) {
		t.Errorf("unshared: %v, want %v", keys, want)
	}
	if os.Geteuid() != 0 && got["locked"].CompanionReadError != locked {
		t.Errorf("an unreadable transcript is reported: %+v", got["locked"])
	}

	_ = os.WriteFile(settings, []byte(`{"sessionDir":"relative/dir"}`), 0o600)
	if _, ok := ids()["set-1"]; ok {
		t.Errorf("a relative sessionDir was read")
	}

	flat := filepath.Join(home, "flat")
	put(filepath.Join(flat, "2026-11-27T15-00-00-000Z_flat-pi.jsonl"), "flat-pi", piLine)
	put(filepath.Join(flat, "2026-11-27T15-00-00-000Z_flat-unknown.jsonl"), "flat-unknown")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", flat)
	got = ids()
	if _, ok := got["flat-pi"]; !ok {
		t.Errorf("PI_CODING_AGENT_SESSION_DIR not read: %v", maps.Keys(got))
	}
	if _, ok := got["flat-unknown"]; ok {
		t.Errorf("a transcript of neither harness in the folder OMP shares was taken")
	}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")

	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	got = ids()
	if _, ok := got["hdr-only"]; ok {
		t.Errorf("a shared agent dir: a transcript of neither harness was taken")
	}
	if _, ok := got["pi-1"]; !ok {
		t.Errorf("a shared agent dir: Pi's own transcript was missed")
	}
	if _, ok := got["locked"]; ok {
		t.Errorf("an unreadable transcript in OMP's project folder is OMP's to report")
	}
	if _, ok := got["late"]; ok {
		t.Errorf("a shared agent dir: a transcript with both harnesses' lines was taken")
	}

	t.Setenv("PI_CODING_AGENT_DIR", "")
	ompSessions := filepath.Join(home, ".omp", "agent", "sessions")
	ompLocked := put(filepath.Join(ompSessions, "2026-11-27T15-00-00-000Z_omp-locked.jsonl"), "omp-locked", piLine)
	_ = os.Chmod(ompLocked, 0)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", ompSessions)
	if os.Geteuid() != 0 {
		if f, ok := ids()["omp-locked"]; !ok || f.CompanionReadError != ompLocked {
			t.Errorf("an unreadable transcript in a Pi folder that is OMP's sessions root, which OMP does not list: %+v", f)
		}
	}
}
