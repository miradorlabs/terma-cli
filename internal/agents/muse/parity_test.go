package muse

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type logLine struct {
	stream string
	at     int64
	text   string
}

func fixtureLines(t *testing.T) []logLine {
	t.Helper()
	var out []logLine
	for _, f := range []struct{ stream, path string }{
		{"", fixturePath()},
		{fixtureChild, filepath.Join("testdata", "sessions", fixtureRoot, "subagent", fixtureChild, sessionFile)},
	} {
		data, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.SplitAfter(string(data), "\n") {
			if line == "" {
				continue
			}
			var e envelope
			_ = json.Unmarshal([]byte(line), &e)
			out = append(out, logLine{stream: f.stream, at: e.RecordedAt, text: line})
		}
	}
	slices.SortStableFunc(out, func(a, b logLine) int { return cmp.Compare(a.at, b.at) })
	return out
}

func eventKeys(events []spool.Event) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		b, _ := json.Marshal(map[string]any{"name": e.Name, "session": e.SessionID, "time": e.Time.UnixNano(), "attrs": e.Attrs})
		out = append(out, string(b))
	}
	slices.Sort(out)
	return out
}

type liveRig struct {
	t     *testing.T
	root  string
	child string
}

func newLiveRig(t *testing.T) *liveRig {
	dir := filepath.Join(t.TempDir(), fixtureRoot)
	rig := &liveRig{t: t, root: filepath.Join(dir, sessionFile), child: filepath.Join(dir, "subagent", fixtureChild, sessionFile)}
	for _, p := range []string{rig.root, rig.child} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return rig
}

func (g *liveRig) append(l logLine, text string) {
	path := g.root
	if l.stream != "" {
		path = g.child
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(text); err != nil {
		g.t.Fatal(err)
	}
}

func roundTrip(t *testing.T, c *cursor) *cursor {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	out := newCursor()
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
	out.normalize()
	return out
}

func sweepOnce(t *testing.T, c *cursor, rule contentRule, path string, col *collector) *cursor {
	t.Helper()
	p := &parser{c: roundTrip(t, c), root: fixtureRoot, rule: rule, out: col}
	if _, err := p.sweepAll(context.Background(), path, nil, nil); err != nil {
		t.Fatal(err)
	}
	return p.c
}

func fullRead(t *testing.T, rule contentRule, path string) []spool.Event {
	t.Helper()
	col := &collector{}
	sweepOnce(t, newCursor(), rule, path, col)
	return col.events
}

func TestLiveSweepsInChunksMatchOneFullRead(t *testing.T) {
	rule := contentRule{prompts: true, tools: true, admit: admitAll}
	want := eventKeys(fullRead(t, rule, fixturePath()))
	lines := fixtureLines(t)
	for _, every := range []int{1, 2, 3, 7, 20} {
		rig := newLiveRig(t)
		col := &collector{}
		c := newCursor()
		for i, l := range lines {
			half := len(l.text) / 2
			rig.append(l, l.text[:half])
			c = sweepOnce(t, c, rule, rig.root, col)
			rig.append(l, l.text[half:])
			if i%every == 0 {
				c = sweepOnce(t, c, rule, rig.root, col)
			}
		}
		c = sweepOnce(t, c, rule, rig.root, col)
		if got := eventKeys(col.events); !slices.Equal(got, want) {
			t.Fatalf("every %d: live sweeps sent %d records, one full read %d\n got %v\nwant %v", every, len(got), len(want), got, want)
		}
		if c.Streams[""].Offset == 0 || c.Streams[fixtureChild].Offset == 0 {
			t.Fatalf("offsets %v", c.offsets())
		}
	}
}

func TestWithheldContentNeverReachesTheSink(t *testing.T) {
	for _, rule := range []contentRule{
		{prompts: false, tools: false, admit: admitAll},
		{prompts: true, tools: false, admit: admitAll},
		{prompts: false, tools: true, admit: nil},
	} {
		events := fullRead(t, rule, fixturePath())
		for _, e := range events {
			if !rule.prompts && (e.Name == semconv.TermaAssistantMessageEvent || e.Attrs[semconv.TermaMessageTextKey] != nil) {
				t.Errorf("%+v: prompt content in %s", rule, e.Name)
			}
			if e.Name == semconv.TermaToolResultEvent || e.Attrs[semconv.GenAIToolCallArgumentsKey] != nil {
				t.Errorf("%+v: tool content in %s", rule, e.Name)
			}
		}
		if n := len(byName(events, semconv.TermaUserMessageEvent)); n != 3 {
			t.Errorf("%+v: %d prompts counted, want 3 kept without their text", rule, n)
		}
		if n := len(byName(events, semconv.TermaToolCallEvent)); n != 15 {
			t.Errorf("%+v: %d tool calls, want 15", rule, n)
		}
	}
}

func byName(events []spool.Event, name string) []spool.Event {
	var out []spool.Event
	for _, e := range events {
		if e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

func TestAPathOutsideTheRouteWithholdsOnlyThatCallsContent(t *testing.T) {
	deny := func(_, target string, _ bool) bool { return !strings.Contains(target, "README") }
	events := fullRead(t, contentRule{prompts: true, tools: true, admit: deny}, fixturePath())
	for _, e := range byName(events, semconv.TermaToolCallEvent) {
		id, _ := e.Attrs[semconv.GenAIToolCallIDKey].(string)
		_, args := e.Attrs[semconv.GenAIToolCallArgumentsKey]
		if want := id != "call_01a23d8404bc03"; args != want {
			t.Errorf("%s (%s) args sent = %v, want %v", id, e.SessionID, args, want)
		}
	}
	for _, e := range byName(events, semconv.TermaToolResultEvent) {
		if e.Attrs[semconv.GenAIToolCallIDKey] == "call_01a23d8404bc03" {
			t.Errorf("README result sent from %s", e.SessionID)
		}
	}
}

func TestADenialBetweenCallAndResultHolds(t *testing.T) {
	pathTools := map[string]bool{"read_file": true, "write_file": true, "edit_file": true, "apply_patch": true, "search": true, "bash": true}
	for _, policyFlip := range []bool{false, true} {
		allowed, tools := true, true
		gate := func(string, string, bool) bool { return allowed }
		rig := newLiveRig(t)
		col := &collector{}
		c := newCursor()
		for _, l := range fixtureLines(t) {
			if strings.Contains(l.text, `"tool_result_batch_committed"`) {
				allowed, tools = policyFlip, !policyFlip
			}
			rig.append(l, l.text)
			c = sweepOnce(t, c, contentRule{prompts: true, tools: tools, admit: gate}, rig.root, col)
		}
		for _, e := range byName(col.events, semconv.TermaToolCallEvent) {
			name, _ := e.Attrs[semconv.GenAIToolNameKey].(string)
			if _, args := e.Attrs[semconv.GenAIToolCallArgumentsKey]; args && (policyFlip || pathTools[name]) {
				t.Errorf("flip %v: arguments of %s sent after a denial", policyFlip, name)
			}
		}
		results := byName(col.events, semconv.TermaToolResultEvent)
		if policyFlip && len(results) > 0 {
			t.Errorf("results sent after the policy withheld tool content: %d", len(results))
		}
		for _, s := range c.Streams {
			for id, call := range s.Calls {
				if call.Args != "" && !call.Admit {
					t.Errorf("withheld arguments of %s kept in the cursor", id)
				}
			}
		}
	}
}

func TestCursorKeepsNoArgumentsOfAWithheldCall(t *testing.T) {
	p := &parser{c: newCursor(), root: fixtureRoot, rule: contentRule{prompts: true, tools: false, admit: admitAll}, out: &collector{}}
	p.c.Workspace = fixtureWS
	p.calls("", "run", []toolCall{{CallID: "c1", Name: "write_file", Args: `{"path":"a.txt","content":"SECRET_CONTENT"}`}})
	b, _ := json.Marshal(p.c)
	if bytes.Contains(b, []byte("SECRET_CONTENT")) {
		t.Fatalf("cursor kept withheld arguments: %s", b)
	}
	if got := p.c.stream("").Calls["c1"].Edits; !slices.Equal(got, []string{fixtureWS + "/a.txt"}) {
		t.Fatalf("edits %v", got)
	}
}
