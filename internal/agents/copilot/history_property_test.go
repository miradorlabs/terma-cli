package copilot

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type cpFoldCall struct {
	id      string
	out     int64
	content string
}

type cpFoldWant struct {
	calls []cpFoldCall
	fork  bool
}

type cpFoldGot struct {
	spans                 []*tracepb.Span
	logs                  []*logspb.LogRecord
	pass1, pass2, carried []int
}

func cpFoldBytes(b []byte) func(int) int {
	return func(k int) int {
		if len(b) == 0 {
			return 0
		}
		v := int(b[0]) % k
		b = b[1:]
		return v
	}
}

func cpFoldChunk(j *fxJournal, inter, origin, apiCall, content string, out int64, opts ...fxOpt) {
	j.ev("assistant.message", map[string]any{"messageId": "m-" + apiCall, "originatingMessageId": origin, "model": "claude-sonnet-4", "content": content,
		"interactionId": inter, "apiCallId": apiCall, "outputTokens": out, "toolRequests": []any{}}, opts...)
}

func cpFoldJournal(next func(int) int) (*fxJournal, cpFoldWant) {
	var want cpFoldWant
	j := (&fxJournal{}).start(fxSession, "/work/app").git("/work/app", "acme/app", "github.com")
	seq, noise := 0, 0
	usage := func(id, initiator string, out int64, opts ...fxOpt) {
		seq++
		j.usage(fxSession, seq, id, initiator, 10, out, opts...)
	}
	if want.fork = next(2) == 1; want.fork {
		j.user("pre", "pp", "PREFORK-TURN").turn("pre")
		usage("c0-0-0", "user", 9)
		cpFoldChunk(j, "pre", "pp", "c0-0-0", "PREFORK-REPLY", 9)
		j.ev("session.info", map[string]any{"infoType": "fork", "message": fxForkMsg(fxOther, "", fxSession, "", "")})
	}
	for ti := range 1 + next(2) {
		inter, origin := "i"+strconv.Itoa(ti), "p"+strconv.Itoa(ti)
		j.user(inter, origin, "PROMPT-"+strconv.Itoa(ti)).turn(inter)
		scopes := [][]fxOpt{nil}
		for s := range next(3) {
			agent, task := fmt.Sprintf("a%d-%d", ti, s), fmt.Sprintf("task-%d-%d", ti, s)
			j.tool(task, "task", map[string]any{"prompt": "go"}, nil)
			j.ev("subagent.started", map[string]any{"toolCallId": task, "agentName": "sub"}, fxAgent(agent))
			scopes = append(scopes, []fxOpt{fxAgent(agent)})
		}
		streams := make([][]func(), len(scopes))
		for s, opts := range scopes {
			org := origin
			if s > 0 {
				org = ""
			}
			for k := range 1 + next(3) {
				id := fmt.Sprintf("c%d-%d-%d", ti, s, k)
				initiator := map[bool]string{true: "user", false: "agent"}[k == 0]
				if s > 0 {
					initiator = "sub-agent"
				}
				uout := int64(next(50))
				streams[s] = append(streams[s], func() { usage(id, initiator, uout, opts...) })
				best, text := uout, ""
				for c := range 1 + next(4) {
					out, piece := int64(next(60)), fmt.Sprintf("%s#%d;", id, c)
					best, text = max(best, out), text+piece
					streams[s] = append(streams[s], func() { cpFoldChunk(j, inter, org, id, piece, out, opts...) })
				}
				want.calls = append(want.calls, cpFoldCall{id: id, out: best, content: text})
			}
		}
		for {
			var live []int
			for s := range streams {
				if len(streams[s]) > 0 {
					live = append(live, s)
				}
			}
			if len(live) == 0 {
				break
			}
			if next(4) == 0 {
				noise++
				switch kind := next(3); {
				case kind == 1:
					j.ev("session.info", map[string]any{"infoType": "notification", "message": "note"})
				default:
					opts := scopes[min(kind, 1)*next(len(scopes))]
					j.tool("n"+strconv.Itoa(noise), "view", map[string]any{"path": "a.go"}, map[string]any{"success": true}, opts...)
				}
			}
			s := live[next(len(live))]
			streams[s][0]()
			streams[s] = streams[s][1:]
		}
	}
	return j, want
}

func cpFoldRead(t *testing.T, j *fxJournal) cpFoldGot {
	t.Helper()
	home := t.TempDir()
	dir := fxWrite(t, home, fxSession, j, map[string]any{"id": fxSession, "cwd": "/work/app", "name": "PREFORK-TITLE"})
	root := filepath.Join(home, "session-state")
	file := agents.HistoryFile{SourceSystem: name, SessionID: fxSession, Path: filepath.Join(dir, copilotEventsName)}
	var got cpFoldGot
	if err := readCopilotHistory(context.Background(), root, file, agents.HistoryReadOptions{}, func(s agents.HistorySegment) error {
		got.pass1 = append(got.pass1, s.RecordCount)
		return nil
	}); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	if err := readCopilotHistory(context.Background(), root, file, agents.HistoryReadOptions{IncludeSupplemental: true}, func(s agents.HistorySegment) error {
		spans, logs := fxSpans(s), fxLogs(s)
		got.pass2, got.carried = append(got.pass2, s.RecordCount), append(got.carried, len(spans)+len(logs))
		got.spans, got.logs = append(got.spans, spans...), append(got.logs, logs...)
		return nil
	}); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	return got
}

func checkCopilotFoldInvariants(got cpFoldGot, want cpFoldWant) []string {
	var v []string
	byText := map[string]int{}
	for i, c := range want.calls {
		byText[messagesJSON("assistant", c.content)] = i
	}
	ids, count := map[string]bool{}, map[string]int{}
	for _, sp := range got.spans {
		if h, ok := fxAttr(sp.GetAttributes(), semconv.TermaSessionHistoricalKey); !ok || !h.GetBoolValue() {
			v = append(v, "span "+sp.GetName()+" lacks terma.session.historical=true")
		}
		id := string(sp.GetTraceId()) + "/" + string(sp.GetSpanId())
		if ids[id] {
			v = append(v, fmt.Sprintf("duplicate (trace_id, span_id) %x/%x on %s", sp.GetTraceId(), sp.GetSpanId(), sp.GetName()))
		}
		ids[id] = true
		if !strings.HasPrefix(sp.GetName(), "chat") {
			continue
		}
		text := fxStr(sp.GetAttributes(), "gen_ai.output.messages")
		i, ok := byText[text]
		if !ok {
			v = append(v, "chat span matches no expected call (split or foreign): "+text)
			continue
		}
		c := want.calls[i]
		count[c.id]++
		if out, _ := fxAttr(sp.GetAttributes(), "gen_ai.usage.output_tokens"); out.GetIntValue() != c.out {
			v = append(v, fmt.Sprintf("call %s output_tokens %d, want max(usage, chunks) %d", c.id, out.GetIntValue(), c.out))
		}
	}
	for _, c := range want.calls {
		if count[c.id] != 1 {
			v = append(v, fmt.Sprintf("call %s emitted %d chat spans, want 1", c.id, count[c.id]))
		}
	}
	for _, lr := range got.logs {
		if h, ok := fxAttr(lr.GetAttributes(), semconv.TermaSessionHistoricalKey); !ok || !h.GetBoolValue() {
			v = append(v, "log "+lr.GetEventName()+" lacks terma.session.historical=true")
		}
	}
	if want.fork {
		if n := len(fxEvents(got.logs, semconv.TermaSessionTitleEvent)); n > 0 {
			v = append(v, fmt.Sprintf("fork uploaded %d inherited titles", n))
		}
		var msgs []proto.Message
		for _, sp := range got.spans {
			msgs = append(msgs, sp)
		}
		for _, lr := range got.logs {
			msgs = append(msgs, lr)
		}
		for _, m := range msgs {
			if b, _ := proto.Marshal(m); bytes.Contains(b, []byte("PREFORK")) {
				v = append(v, "pre-fork content uploaded after the fork boundary")
			}
		}
	}
	if !slices.Equal(got.pass1, got.pass2) || !slices.Equal(got.pass2, got.carried) {
		v = append(v, fmt.Sprintf("record counts: pass 1 %v, pass 2 %v, carried %v", got.pass1, got.pass2, got.carried))
	}
	return v
}

func TestCopilotStreamingFoldSafetyProperty(t *testing.T) {
	for i := range 200 {
		rng := rand.New(rand.NewPCG(uint64(i), 71))
		j, want := cpFoldJournal(rng.IntN)
		if v := checkCopilotFoldInvariants(cpFoldRead(t, j), want); len(v) > 0 {
			t.Fatalf("seed %d: %s\njournal:\n%s", i, strings.Join(v, "\n"), j.text())
		}
	}
}

func FuzzCopilotStreamInterleaving(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{1, 0, 1, 0, 5, 1, 3, 9, 0, 4, 0, 2})
	f.Add([]byte{0, 1, 2, 2, 49, 3, 59, 0, 1, 7, 1, 1, 2, 3, 4, 5, 6, 7, 8, 9, 0, 3, 1, 2})
	f.Fuzz(func(t *testing.T, prog []byte) {
		j, want := cpFoldJournal(cpFoldBytes(prog[:min(len(prog), 512)]))
		if v := checkCopilotFoldInvariants(cpFoldRead(t, j), want); len(v) > 0 {
			t.Fatalf("%s\njournal:\n%s", strings.Join(v, "\n"), j.text())
		}
	})
}

func cpFoldChats(got cpFoldGot) map[string]int64 {
	out := map[string]int64{}
	for _, sp := range fxNamed(got.spans, "chat") {
		n, _ := fxAttr(sp.GetAttributes(), "gen_ai.usage.output_tokens")
		out[fxStr(sp.GetAttributes(), "gen_ai.output.messages")] = n.GetIntValue()
	}
	return out
}

func TestCopilotInterleavingPreconditions(t *testing.T) {
	msg := func(s string) string { return messagesJSON("assistant", s) }
	base := func() *fxJournal {
		return (&fxJournal{}).start(fxSession, "/work/app").git("/work/app", "acme/app", "github.com").user("i0", "p0", "P").turn("i0")
	}
	j := base()
	cpFoldChunk(j, "i0", "p0", "c1", "A;", 3)
	j.usage(fxSession, 1, "c1", "user", 10, 2)
	cpFoldChunk(j, "i0", "p0", "c1", "B;", 7)
	if got, want := cpFoldChats(cpFoldRead(t, j)), map[string]int64{msg("B;"): 7, msg("A;"): 3}; !maps.Equal(got, want) {
		t.Errorf("chunk,usage,chunk: chats %v, want the current split %v", got, want)
	}
	j = base().usage(fxSession, 1, "A", "user", 10, 1).usage(fxSession, 2, "B", "agent", 10, 1)
	cpFoldChunk(j, "i0", "p0", "A", "A1;", 4)
	cpFoldChunk(j, "i0", "p0", "B", "B1;", 5)
	cpFoldChunk(j, "i0", "p0", "A", "A2;", 6)
	if got, want := cpFoldChats(cpFoldRead(t, j)), map[string]int64{msg("A1;"): 4, msg("B1;"): 5, msg("A2;"): 6}; !maps.Equal(got, want) {
		t.Errorf("same-scope A,B,A: chats %v, want the current split %v", got, want)
	}
}

func TestCopilotFoldCheckerRejectsViolations(t *testing.T) {
	j, want := cpFoldJournal(cpFoldBytes([]byte{1, 0, 1, 0, 5, 1, 3, 9, 0, 4, 0, 2}))
	clean := cpFoldRead(t, j)
	if !want.fork || len(want.calls) != 2 || len(fxNamed(clean.spans, "chat")) != 2 {
		t.Fatalf("fixture drifted: fork %v, calls %+v", want.fork, want.calls)
	}
	if v := checkCopilotFoldInvariants(clean, want); len(v) > 0 {
		t.Fatalf("clean output rejected: %v", v)
	}
	copyGot := func() cpFoldGot {
		g := cpFoldGot{pass1: slices.Clone(clean.pass1), pass2: slices.Clone(clean.pass2), carried: slices.Clone(clean.carried)}
		for _, sp := range clean.spans {
			g.spans = append(g.spans, proto.Clone(sp).(*tracepb.Span))
		}
		for _, lr := range clean.logs {
			g.logs = append(g.logs, proto.Clone(lr).(*logspb.LogRecord))
		}
		return g
	}
	chat := func(g cpFoldGot) *tracepb.Span { return fxNamed(g.spans, "chat")[0] }
	set := func(sp *tracepb.Span, kv *commonpb.KeyValue) {
		sp.Attributes = append(slices.DeleteFunc(sp.Attributes, func(a *commonpb.KeyValue) bool { return a.GetKey() == kv.GetKey() }), kv)
	}
	for _, tc := range []struct {
		name, want string
		mutate     func(*cpFoldGot)
	}{
		{"duplicate span id", "duplicate (trace_id, span_id)", func(g *cpFoldGot) { g.spans = append(g.spans, proto.Clone(chat(*g)).(*tracepb.Span)) }},
		{"missing call", "emitted 0 chat spans", func(g *cpFoldGot) {
			c := chat(*g)
			g.spans = slices.DeleteFunc(g.spans, func(sp *tracepb.Span) bool { return sp == c })
		}},
		{"undercounted tokens", "output_tokens", func(g *cpFoldGot) { set(chat(*g), kvInt("gen_ai.usage.output_tokens", 1)) }},
		{"split call", "matches no expected call", func(g *cpFoldGot) {
			set(chat(*g), kvStr("gen_ai.output.messages", messagesJSON("assistant", "c0-0-0#0;")))
		}},
		{"pre-fork turn leak", "pre-fork content", func(g *cpFoldGot) {
			set(g.spans[0], kvStr("gen_ai.input.messages", messagesJSON("user", "PREFORK-TURN")))
		}},
		{"pre-fork title leak", "inherited titles", func(g *cpFoldGot) {
			g.logs = append(g.logs, &logspb.LogRecord{EventName: semconv.TermaSessionTitleEvent, Attributes: []*commonpb.KeyValue{kvBool(semconv.TermaSessionHistoricalKey, true)}})
		}},
		{"count parity mismatch", "record counts", func(g *cpFoldGot) { g.pass1[0]++ }},
		{"carried count mismatch", "record counts", func(g *cpFoldGot) { g.carried[0]-- }},
		{"historical dropped", "lacks terma.session.historical", func(g *cpFoldGot) { set(g.spans[0], kvBool(semconv.TermaSessionHistoricalKey, false)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := copyGot()
			tc.mutate(&g)
			v := checkCopilotFoldInvariants(g, want)
			if !slices.ContainsFunc(v, func(s string) bool { return strings.Contains(s, tc.want) }) {
				t.Errorf("violations %q lack %q", v, tc.want)
			}
		})
	}
}
