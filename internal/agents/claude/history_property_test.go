package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	claudePropSID    = "44444444-5555-6666-7777-888888888888"
	claudePropOrigID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	claudePropSubID  = "sub1"
)

type claudeChooser interface{ IntN(n int) int }

type claudeByteChooser struct {
	b []byte
	i int
}

func (c *claudeByteChooser) IntN(n int) int {
	if c.i >= len(c.b) {
		return 0
	}
	c.i++
	return int(c.b[c.i-1]) % n
}

type claudePropCall struct {
	key, event, agent, cwd string
	out                    int64
}

type claudePropExpect struct {
	sid     string
	calls   []claudePropCall
	prompts []string
}

type claudePropChunk struct {
	out  int64
	stop string
}

func claudeFoldOutput(chunks []claudePropChunk) int64 {
	cur, has := int64(-1), false
	for _, ch := range chunks {
		if !has || ch.stop != "" || ch.out >= cur {
			cur, has = ch.out, true
		}
	}
	return cur
}

type claudePropGen struct {
	main, sub []string
	exp       claudePropExpect
	n         int
}

func (g *claudePropGen) add(toSub bool, m map[string]any) {
	g.n++
	if _, ok := m["sessionId"]; !ok {
		m["sessionId"] = g.exp.sid
	}
	m["uuid"] = fmt.Sprintf("u%d", g.n)
	m["timestamp"] = fmt.Sprintf("2026-11-20T10:%02d:%02dZ", g.n/60%60, g.n%60)
	if toSub {
		m["agentId"] = claudePropSubID
	}
	b, _ := json.Marshal(m)
	if toSub {
		g.sub = append(g.sub, string(b))
	} else {
		g.main = append(g.main, string(b))
	}
}

func (g *claudePropGen) prompt(toSub bool, cwd, text string, extra map[string]any) {
	m := map[string]any{"type": "user", "cwd": cwd, "message": map[string]any{"role": "user", "content": text}}
	for k, v := range extra {
		m[k] = v
	}
	g.add(toSub, m)
	if !toSub && !strings.HasPrefix(text, "COPIED_") {
		g.exp.prompts = append(g.exp.prompts, text)
	}
}

func (g *claudePropGen) nonHumanUser(toSub bool, cwd string, content any, extra map[string]any) {
	m := map[string]any{"type": "user", "cwd": cwd, "message": map[string]any{"role": "user", "content": content}}
	for k, v := range extra {
		m[k] = v
	}
	g.add(toSub, m)
}

func (g *claudePropGen) noise(c claudeChooser, toSub bool, cwd, toolID string) {
	switch c.IntN(4) {
	case 0:
		g.nonHumanUser(toSub, cwd, "<local-command-stdout>NOISE</local-command-stdout>", nil)
	case 1:
		g.nonHumanUser(toSub, cwd, "<bash-stdout>NOISE</bash-stdout><bash-stderr></bash-stderr>", nil)
	case 2:
		g.nonHumanUser(toSub, cwd, "[Request interrupted by user for tool use]", nil)
	default:
		g.nonHumanUser(toSub, cwd, []any{
			map[string]any{"type": "tool_result", "tool_use_id": toolID, "content": "out"},
			map[string]any{"type": "text", "text": "[Request interrupted by user for tool use]"},
		}, nil)
	}
}

func (g *claudePropGen) builtin(c claudeChooser, toSub bool, cwd string) {
	if c.IntN(2) == 0 {
		g.nonHumanUser(toSub, cwd, "<local-command-caveat>Caveat: local</local-command-caveat>", map[string]any{"isMeta": true})
		g.nonHumanUser(toSub, cwd, "<command-name>/sandbox</command-name>\n<command-message>sandbox</command-message>\n<command-args></command-args>", nil)
		return
	}
	g.nonHumanUser(toSub, cwd, "<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args></command-args>", nil)
}

func (g *claudePropGen) toolResult(toSub bool, cwd, toolID string, extra map[string]any) {
	m := map[string]any{"type": "user", "cwd": cwd, "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": toolID, "content": "out"}}}}
	for k, v := range extra {
		m[k] = v
	}
	g.add(toSub, m)
}

func (g *claudePropGen) chunk(toSub bool, cwd string, ids map[string]any, msgID, model string, ch claudePropChunk, toolID, text string, extra map[string]any) {
	content := []any{map[string]any{"type": "text", "text": text}}
	if toolID != "" {
		content = []any{map[string]any{"type": "tool_use", "id": toolID, "name": "Bash", "input": map[string]any{"command": "ls"}}}
	}
	msg := map[string]any{"id": msgID, "role": "assistant", "model": model, "content": content}
	if ch.out >= 0 {
		msg["usage"] = map[string]any{"input_tokens": 10, "output_tokens": ch.out}
	}
	if ch.stop != "" {
		msg["stop_reason"] = ch.stop
	}
	m := map[string]any{"type": "assistant", "cwd": cwd, "message": msg}
	for k, v := range ids {
		m[k] = v
	}
	for k, v := range extra {
		m[k] = v
	}
	g.add(toSub, m)
}

func genClaudeStream(c claudeChooser) *claudePropGen {
	g := &claudePropGen{exp: claudePropExpect{sid: claudePropSID}}
	cwds := []string{"/work/a", "/work/b"}
	briefed := false
	nReq := 1 + c.IntN(5)
	for i := range nReq {
		cwd := cwds[c.IntN(2)]
		toSub := c.IntN(4) == 3
		if toSub && !briefed {
			briefed = true
			g.prompt(true, cwd, "SUB_BRIEF", nil)
		}
		if c.IntN(2) == 0 {
			g.prompt(toSub, cwd, fmt.Sprintf("PROMPT_%d", i), nil)
		}
		rid, ref := fmt.Sprintf("req_%d", i), fmt.Sprintf("ref_%d", i)
		ids := map[string]any{}
		key := rid
		switch c.IntN(3) {
		case 0:
			ids["requestId"] = rid
		case 1:
			ids["requestId"], ids["requestRef"] = rid, ref
		default:
			ids["requestRef"] = ref
			key = ref
		}
		if c.IntN(2) == 0 {
			g.add(toSub, map[string]any{"type": "api-request", "id": ref, "querySource": "repl_main_thread", "params": map[string]any{"model": "claude-opus-5-5"}})
		}
		nChunks := 1 + c.IntN(4)
		var chunks []claudePropChunk
		lastTool := ""
		for k := range nChunks {
			if k > 0 {
				for range c.IntN(3) {
					switch c.IntN(6) {
					case 0:
						g.toolResult(toSub, cwd, cmp.Or(lastTool, "tu_unknown"), nil)
					case 1:
						g.add(toSub, map[string]any{"type": "user", "isMeta": true, "cwd": cwd, "message": map[string]any{"role": "user", "content": "META"}})
					case 2:
						g.add(toSub, map[string]any{"type": "api-request", "id": ref, "params": map[string]any{}})
					case 3:
						g.noise(c, toSub, cwd, cmp.Or(lastTool, "tu_unknown"))
					case 4:
						g.builtin(c, toSub, cwd)
					default:
						g.toolResult(toSub, cwd, "tu_other", map[string]any{"isMeta": true})
					}
				}
			}
			ch := claudePropChunk{out: int64(c.IntN(64))}
			toolID := ""
			if c.IntN(2) == 1 {
				toolID = fmt.Sprintf("tu_%d_%d", i, k)
				lastTool = toolID
			}
			if k == nChunks-1 && c.IntN(4) != 0 {
				ch.stop = "end_turn"
			}
			chunks = append(chunks, ch)
			g.chunk(toSub, cwd, ids, fmt.Sprintf("msg_%d", i), "claude-opus-5-5", ch, toolID, "reply", nil)
		}
		agent := ""
		if toSub {
			agent = claudePropSubID
		}
		g.exp.calls = append(g.exp.calls, claudePropCall{key: key, event: "api_request", agent: agent, cwd: cwd, out: claudeFoldOutput(chunks)})
	}
	if c.IntN(3) == 0 {
		g.prompt(false, cwds[0], "TRAILING_PROMPT", nil)
	}
	return g
}

func genClaudeFork(c claudeChooser) *claudePropGen {
	g := &claudePropGen{exp: claudePropExpect{sid: claudePropSID}}
	const cwd = "/work/a"
	mode := c.IntN(4)
	nullish := []any{nil, map[string]any{}}
	mark := func(isAsst bool) map[string]any {
		switch mode {
		case 0:
			return map[string]any{"sessionId": claudePropOrigID}
		case 1:
			m := map[string]any{}
			if v := c.IntN(3); v < 2 {
				m["forkedFrom"] = nullish[v]
			}
			if isAsst {
				m["requestSessionId"] = claudePropOrigID
			}
			return m
		default:
			m := map[string]any{"forkedFrom": map[string]any{"sessionId": claudePropOrigID, "messageUuid": "m"}}
			if isAsst && mode == 2 {
				m["requestSessionId"] = claudePropOrigID
			}
			return m
		}
	}
	junk := func() {
		m := map[string]any{"type": "assistant", "cwd": cwd}
		if v := c.IntN(3); v < 2 {
			m["message"] = nullish[v]
		}
		g.add(false, m)
	}
	copies := c.IntN(4)
	for k := range copies {
		g.prompt(false, cwd, fmt.Sprintf("COPIED_P_%d", k), mark(false))
		for range c.IntN(3) {
			switch c.IntN(4) {
			case 3:
				g.chunk(false, cwd, nil, fmt.Sprintf("cu_%d", k), "<synthetic>", claudePropChunk{out: -1}, "", "No response requested.", nil)
			case 0:
				g.chunk(false, cwd, nil, fmt.Sprintf("cs_%d", k), "<synthetic>", claudePropChunk{out: -1}, "", "COPIED_SYNTH", mark(true))
			case 1:
				e := mark(true)
				e["isApiErrorMessage"] = true
				if mode == 1 {
					e["requestSessionId"] = claudePropOrigID
				}
				g.chunk(false, cwd, nil, fmt.Sprintf("ce_%d", k), "<synthetic>", claudePropChunk{out: -1}, "", "COPIED_ERR", e)
			default:
				junk()
			}
		}
		ids := map[string]any{"requestId": fmt.Sprintf("COPIED_req_%d", k)}
		g.chunk(false, cwd, ids, "cm", "claude-opus-5-5", claudePropChunk{out: 500}, fmt.Sprintf("ctu_%d", k), "", mark(true))
		g.toolResult(false, cwd, fmt.Sprintf("ctu_%d", k), mark(false))
		g.chunk(false, cwd, ids, "cm", "claude-opus-5-5", claudePropChunk{out: 900, stop: "end_turn"}, "", "COPIED_R", mark(true))
	}
	if copies > 0 {
		for t := range c.IntN(3) {
			g.prompt(false, cwd, fmt.Sprintf("COPIED_TAIL_%d", t), mark(false))
		}
	}
	nTurns := 1 + c.IntN(3)
	for i := range nTurns {
		nPrompts := 1 + c.IntN(2)
		if i == 0 && mode == 1 && copies > 0 {
			nPrompts = 1
		}
		if c.IntN(3) == 0 {
			g.builtin(c, false, cwd)
		}
		for p := range nPrompts {
			g.prompt(false, cwd, fmt.Sprintf("NATIVE_P_%d_%d", i, p), nil)
		}
		if c.IntN(3) == 0 {
			g.noise(c, false, cwd, "tu_none")
		}
		if c.IntN(3) == 0 {
			junk()
		}
		if c.IntN(3) == 0 {
			model := []string{"<synthetic>", "claude-opus-5-5"}[c.IntN(2)]
			eid := fmt.Sprintf("err_%d", i)
			g.chunk(false, cwd, nil, eid, model, claudePropChunk{out: -1}, "", "API Error: 529", map[string]any{"isApiErrorMessage": true})
			g.exp.calls = append(g.exp.calls, claudePropCall{key: eid, event: "api_error", cwd: cwd, out: -1})
			g.prompt(false, cwd, fmt.Sprintf("NATIVE_RETRY_%d", i), nil)
		}
		if i == nTurns-1 && c.IntN(3) == 0 {
			break
		}
		if c.IntN(3) == 0 {
			g.chunk(false, cwd, nil, "ns", "<synthetic>", claudePropChunk{out: -1}, "", "No response requested.", nil)
		}
		ids := map[string]any{"requestId": fmt.Sprintf("req_%d", i)}
		ch := []claudePropChunk{{out: int64(c.IntN(64))}, {out: int64(c.IntN(64)), stop: "end_turn"}}
		g.chunk(false, cwd, ids, fmt.Sprintf("nm_%d", i), "claude-opus-5-5", ch[0], fmt.Sprintf("ntu_%d", i), "", nil)
		g.toolResult(false, cwd, fmt.Sprintf("ntu_%d", i), nil)
		g.chunk(false, cwd, ids, fmt.Sprintf("nm_%d", i), "claude-opus-5-5", ch[1], "", "NATIVE_R", nil)
		g.exp.calls = append(g.exp.calls, claudePropCall{key: fmt.Sprintf("req_%d", i), event: "api_request", cwd: cwd, out: claudeFoldOutput(ch)})
	}
	if c.IntN(2) == 0 {
		g.prompt(true, cwd, "SUB_BRIEF", nil)
		g.add(true, map[string]any{"type": "user", "cwd": cwd, "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "SUB_BLOCK_PROMPT"}}}})
		ch := claudePropChunk{out: int64(c.IntN(64)), stop: "end_turn"}
		g.chunk(true, cwd, map[string]any{"requestId": "req_sub"}, "sm", "claude-haiku-5-5", ch, "", "SUB_R", nil)
		g.exp.calls = append(g.exp.calls, claudePropCall{key: "req_sub", event: "api_request", agent: claudePropSubID, cwd: cwd, out: ch.out})
	}
	return g
}

func readClaudePropGen(t testing.TB, g *claudePropGen) []agents.HistorySegment {
	t.Helper()
	dir := t.TempDir()
	file := agents.HistoryFile{SourceSystem: "claude", SessionID: g.exp.sid, Path: filepath.Join(dir, g.exp.sid+".jsonl")}
	write := func(path string, lines []string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(file.Path, g.main)
	if len(g.sub) > 0 {
		sub := filepath.Join(dir, g.exp.sid, "subagents", "agent-"+claudePropSubID+".jsonl")
		write(sub, g.sub)
		file.ExtraPaths = []string{sub}
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), file, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return segs
}

func checkClaudeFoldInvariants(segs []agents.HistorySegment, exp claudePropExpect) []string {
	var v []string
	want := map[string]claudePropCall{}
	for _, c := range exp.calls {
		want[exp.sid+"|"+c.key] = c
	}
	seen := map[string]int{}
	var prompts []string
	next := int64(1)
	for _, seg := range segs {
		if seg.SessionID != exp.sid {
			v = append(v, fmt.Sprintf("segment session %q, want %q", seg.SessionID, exp.sid))
		}
		if _, err := proto.Marshal(seg.NativeLogs); err != nil {
			v = append(v, "protobuf marshal: "+err.Error())
		}
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			if !kvBoolTrue(rl.GetResource().GetAttributes(), semconv.TermaSessionHistoricalKey) {
				v = append(v, "resource lacks terma.session.historical=true")
			}
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					a := lr.GetAttributes()
					name := kvStr(a, "event.name")
					if seq := kvInt(a, "event.sequence"); seq != next {
						v = append(v, fmt.Sprintf("%s event.sequence=%d, want %d", name, seq, next))
						next = seq
					}
					next++
					if !kvBoolTrue(a, semconv.TermaSessionHistoricalKey) {
						v = append(v, name+" lacks terma.session.historical=true")
					}
					for _, kv := range a {
						if strings.Contains(kv.GetValue().GetStringValue(), "COPIED_") {
							v = append(v, fmt.Sprintf("copied fork content in %s %s=%q", name, kv.GetKey(), kv.GetValue().GetStringValue()))
						}
					}
					switch name {
					case "api_request", "api_error":
						id := kvStr(a, "session.id") + "|" + cmp.Or(kvStr(a, "request_id"), kvStr(a, "client_request_id"))
						seen[id]++
						w, ok := want[id]
						if !ok {
							v = append(v, "unexpected model call "+id)
							continue
						}
						if name != w.event || kvInt(a, "output_tokens") != w.out || kvStr(a, "agent_id") != w.agent || seg.Cwd != w.cwd {
							v = append(v, fmt.Sprintf("model call %s = %s output_tokens=%d agent_id=%q cwd=%q, want %s %d %q %q", id, name, kvInt(a, "output_tokens"), kvStr(a, "agent_id"), seg.Cwd, w.event, w.out, w.agent, w.cwd))
						}
					case "user_prompt":
						if ag := kvStr(a, "agent_id"); ag != "" {
							v = append(v, "subagent user_prompt from "+ag)
						}
						prompts = append(prompts, kvStr(a, "prompt"))
					}
				}
			}
		}
	}
	for id, n := range seen {
		if n > 1 {
			v = append(v, fmt.Sprintf("model call %s emitted %d times", id, n))
		}
	}
	for _, c := range exp.calls {
		if seen[exp.sid+"|"+c.key] == 0 {
			v = append(v, "missing model call "+exp.sid+"|"+c.key)
		}
	}
	if !slices.Equal(prompts, exp.prompts) {
		v = append(v, fmt.Sprintf("user prompts %q, want %q", prompts, exp.prompts))
	}
	slices.Sort(v)
	return v
}

func assertClaudeProp(t testing.TB, label string, g *claudePropGen) {
	t.Helper()
	if v := checkClaudeFoldInvariants(readClaudePropGen(t, g), g.exp); len(v) > 0 {
		t.Fatalf("%s: %d violations:\n%s\nmain transcript:\n%s\nsubagent transcript:\n%s", label, len(v), strings.Join(v, "\n"), strings.Join(g.main, "\n"), strings.Join(g.sub, "\n"))
	}
}

func TestClaudeStreamingFoldSafetyProperty(t *testing.T) {
	t.Run("TriggerMidStreamUser", func(t *testing.T) {
		g := &claudePropGen{exp: claudePropExpect{sid: claudePropSID}}
		ids := map[string]any{"requestId": "R1"}
		g.prompt(false, "/work/a", "PROMPT", nil)
		g.chunk(false, "/work/a", ids, "m1", "claude-opus-5-5", claudePropChunk{out: 3}, "tu1", "", nil)
		g.toolResult(false, "/work/a", "tu1", nil)
		g.chunk(false, "/work/a", ids, "m1", "claude-opus-5-5", claudePropChunk{out: 42, stop: "end_turn"}, "", "done", nil)
		g.exp.calls = []claudePropCall{{key: "R1", event: "api_request", cwd: "/work/a", out: 42}}
		assertClaudeProp(t, "R1(out=3) -> user(tool_result) -> R1(out=42,end_turn)", g)
	})
	t.Run("RandomizedInterleavings", func(t *testing.T) {
		r := rand.New(rand.NewPCG(71, 4))
		for i := range 200 {
			assertClaudeProp(t, fmt.Sprintf("iteration %d", i), genClaudeStream(r))
		}
	})
}

func TestClaudeInterleavingPreconditions(t *testing.T) {
	g := &claudePropGen{exp: claudePropExpect{sid: claudePropSID}}
	for _, s := range []struct {
		rid string
		ch  claudePropChunk
	}{{"R1", claudePropChunk{out: 3}}, {"R2", claudePropChunk{out: 5}}, {"R1", claudePropChunk{out: 42, stop: "end_turn"}}, {"R2", claudePropChunk{out: 19, stop: "end_turn"}}} {
		g.chunk(false, "/work/a", map[string]any{"requestId": s.rid}, "m-"+s.rid, "claude-opus-5-5", s.ch, "", "x", nil)
	}
	var got []string
	for _, seg := range readClaudePropGen(t, g) {
		for _, lr := range seg.NativeLogs.GetResourceLogs()[0].GetScopeLogs()[0].GetLogRecords() {
			if a := lr.GetAttributes(); kvStr(a, "event.name") == "api_request" {
				got = append(got, fmt.Sprintf("%s:%d", kvStr(a, "request_id"), kvInt(a, "output_tokens")))
			}
		}
	}
	if want := "R1:3,R2:5,R1:42,R2:19"; strings.Join(got, ",") != want {
		t.Fatalf("single-slot p.pending on interleaved R1,R2,R1,R2 emitted %v, want %s; the interleaving precondition changed, so update the fold property domain", got, want)
	}
}

func FuzzClaudeHistoryStreamInterleaving(f *testing.F) {
	f.Add([]byte{0, 0, 1, 0, 0, 1, 1, 3, 1, 1, 0, 42, 0, 1})
	f.Add([]byte{4, 1, 3, 0, 2, 0, 3, 7, 0, 2, 1, 2, 9, 1, 3, 1, 0, 3, 2, 60, 0, 0, 1, 0, 1, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 512 {
			return
		}
		assertClaudeProp(t, "fuzz", genClaudeStream(&claudeByteChooser{b: data}))
	})
}

func TestClaudeForkPrefixProperty(t *testing.T) {
	r := rand.New(rand.NewPCG(71, 280))
	for i := range 200 {
		assertClaudeProp(t, fmt.Sprintf("iteration %d", i), genClaudeFork(r))
	}
}

func claudePropPrompts(t *testing.T, g *claudePropGen) []string {
	var got []string
	for _, seg := range readClaudePropGen(t, g) {
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					if a := lr.GetAttributes(); kvStr(a, "event.name") == "user_prompt" {
						got = append(got, kvStr(a, "prompt"))
					}
				}
			}
		}
	}
	return got
}

func TestClaudeForkPrefixKnownLimits(t *testing.T) {
	copied := func(g *claudePropGen) {
		g.prompt(false, "/work/a", "COPIED_P", nil)
		g.chunk(false, "/work/a", map[string]any{"requestId": "COPIED_R"}, "cm", "claude-opus-5-5", claudePropChunk{out: 9, stop: "end_turn"}, "", "r", map[string]any{"requestSessionId": claudePropOrigID})
	}
	t.Run("UnmarkedCopiedTailAtEOF", func(t *testing.T) {
		g := &claudePropGen{exp: claudePropExpect{sid: claudePropSID}}
		copied(g)
		g.prompt(false, "/work/a", "COPIED_TAIL", nil)
		if got := claudePropPrompts(t, g); !slices.Equal(got, []string{"COPIED_TAIL"}) {
			t.Fatalf("user prompts = %q; a held unmarked prompt at EOF after copies is uploaded as the fork's own (accepted in #280); update this pin if the parser can now tell it apart", got)
		}
	})
	t.Run("TwoNativePromptsBeforeFirstReply", func(t *testing.T) {
		g := &claudePropGen{exp: claudePropExpect{sid: claudePropSID}}
		copied(g)
		g.prompt(false, "/work/a", "NATIVE_0", nil)
		g.prompt(false, "/work/a", "NATIVE_1", nil)
		g.chunk(false, "/work/a", map[string]any{"requestId": "R1"}, "m1", "claude-opus-5-5", claudePropChunk{out: 4, stop: "end_turn"}, "", "r", nil)
		if got := claudePropPrompts(t, g); !slices.Equal(got, []string{"NATIVE_1"}) {
			t.Fatalf("user prompts = %q; after unmarked copies only the last held prompt is kept (accepted in #280); update this pin if the parser can now tell them apart", got)
		}
	})
	model := "<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args></command-args>"
	for _, reply := range []bool{false, true} {
		t.Run(fmt.Sprintf("BuiltinAfterNativePrompt/reply=%v", reply), func(t *testing.T) {
			g := &claudePropGen{exp: claudePropExpect{sid: claudePropSID}}
			copied(g)
			g.prompt(false, "/work/a", "NATIVE_N", nil)
			g.nonHumanUser(false, "/work/a", model, nil)
			if reply {
				g.chunk(false, "/work/a", map[string]any{"requestId": "R1"}, "m1", "claude-opus-5-5", claudePropChunk{out: 4, stop: "end_turn"}, "", "r", nil)
			}
			if got := claudePropPrompts(t, g); len(got) != 0 {
				t.Fatalf("user prompts = %q; after unmarked copies a builtin takes the last held slot, so the native prompt before it is dropped like TwoNativePromptsBeforeFirstReply; update this pin if the parser can now tell them apart", got)
			}
		})
	}
	for _, tail := range []string{"<local-command-stdout>x</local-command-stdout>", "[Request interrupted by user]"} {
		t.Run("UnmarkedCopiedTailThenNoiseAtEOF/"+tail[:6], func(t *testing.T) {
			g := &claudePropGen{exp: claudePropExpect{sid: claudePropSID}}
			copied(g)
			g.prompt(false, "/work/a", "COPIED_TAIL", nil)
			g.nonHumanUser(false, "/work/a", tail, nil)
			if got := claudePropPrompts(t, g); !slices.Equal(got, []string{"COPIED_TAIL"}) {
				t.Fatalf("user prompts = %q; skipped noise after a held unmarked tail leaves UnmarkedCopiedTailAtEOF unchanged; update this pin if the parser can now tell it apart", got)
			}
		})
	}
}

func FuzzClaudeForkPrefix(f *testing.F) {
	f.Add([]byte{1, 2, 1, 1, 0, 1, 1, 0, 0, 0, 0, 1, 0, 2})
	f.Add([]byte{2, 1, 0, 0, 2, 2, 1, 1, 0, 0, 1, 0, 1, 3, 5})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 512 {
			return
		}
		assertClaudeProp(t, "fuzz", genClaudeFork(&claudeByteChooser{b: data}))
	})
}

func claudePropSeg(cwd string, recs ...*logspb.LogRecord) agents.HistorySegment {
	return agents.HistorySegment{SessionID: claudePropSID, Cwd: cwd, NativeLogs: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  &resourcepb.Resource{Attributes: []*commonpb.KeyValue{boolKV(semconv.TermaSessionHistoricalKey, true)}},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: recs}},
	}}}}
}

func claudePropRec(seq int64, name string, kv ...*commonpb.KeyValue) *logspb.LogRecord {
	return &logspb.LogRecord{Attributes: append([]*commonpb.KeyValue{strKV("event.name", name), strKV("session.id", claudePropSID), intKV("event.sequence", seq), boolKV(semconv.TermaSessionHistoricalKey, true)}, kv...)}
}

func TestClaudeFoldCheckerRejectsViolations(t *testing.T) {
	exp := claudePropExpect{sid: claudePropSID, prompts: []string{"P"}, calls: []claudePropCall{{key: "R1", event: "api_request", cwd: "/w", out: 42}}}
	prompt := func(seq int64) *logspb.LogRecord { return claudePropRec(seq, "user_prompt", strKV("prompt", "P")) }
	call := func(seq, out int64) *logspb.LogRecord {
		return claudePropRec(seq, "api_request", strKV("request_id", "R1"), intKV("output_tokens", out))
	}
	if v := checkClaudeFoldInvariants([]agents.HistorySegment{claudePropSeg("/w", prompt(1), call(2, 42))}, exp); len(v) != 0 {
		t.Fatalf("valid output rejected: %v", v)
	}
	cases := map[string]struct {
		segs []agents.HistorySegment
		want string
	}{
		"duplicate request_id":         {[]agents.HistorySegment{claudePropSeg("/w", prompt(1), call(2, 3), call(3, 42))}, "emitted 2 times"},
		"missing api_request":          {[]agents.HistorySegment{claudePropSeg("/w", prompt(1))}, "missing model call"},
		"undercounted output_tokens":   {[]agents.HistorySegment{claudePropSeg("/w", prompt(1), call(2, 3))}, "output_tokens=3"},
		"non-contiguous sequence":      {[]agents.HistorySegment{claudePropSeg("/w", prompt(1), call(3, 42))}, "event.sequence=3, want 2"},
		"sequence not starting at one": {[]agents.HistorySegment{claudePropSeg("/w", prompt(2), call(3, 42))}, "event.sequence=2, want 1"},
		"call in wrong cwd segment":    {[]agents.HistorySegment{claudePropSeg("/w", prompt(1)), claudePropSeg("/x", call(2, 42))}, `cwd="/x"`},
		"missing historical":           {[]agents.HistorySegment{claudePropSeg("/w", prompt(1), &logspb.LogRecord{Attributes: call(2, 42).GetAttributes()[:3]})}, "api_request lacks terma.session.historical"},
	}
	forkCases := map[string]struct {
		segs []agents.HistorySegment
		want string
	}{
		"leaked copied-prefix prompt":  {[]agents.HistorySegment{claudePropSeg("/w", claudePropRec(1, "user_prompt", strKV("prompt", "COPIED_P_0")), prompt(2), call(3, 42))}, "copied fork content"},
		"double-counted parent call":   {[]agents.HistorySegment{claudePropSeg("/w", prompt(1), claudePropRec(2, "api_request", strKV("request_id", "COPIED_req_0")), call(3, 42))}, "unexpected model call"},
		"subagent user_prompt":         {[]agents.HistorySegment{claudePropSeg("/w", prompt(1), claudePropRec(2, "user_prompt", strKV("prompt", "SUB_BRIEF"), strKV("agent_id", "sub1")), call(3, 42))}, "subagent user_prompt"},
		"lost native first prompt":     {[]agents.HistorySegment{claudePropSeg("/w", call(1, 42))}, "user prompts"},
		"fork non-contiguous sequence": {[]agents.HistorySegment{claudePropSeg("/w", prompt(1)), claudePropSeg("/w", call(4, 42))}, "event.sequence=4, want 2"},
		"call without usage":           {[]agents.HistorySegment{claudePropSeg("/w", prompt(1), claudePropRec(2, "api_request", strKV("request_id", "R1")))}, "want api_request 42"},
	}
	for name, tc := range forkCases {
		cases[name] = tc
	}
	for name, tc := range cases {
		v := checkClaudeFoldInvariants(tc.segs, exp)
		if !strings.Contains(strings.Join(v, "\n"), tc.want) {
			t.Errorf("%s: violations %q do not include %q", name, v, tc.want)
		}
	}
}
