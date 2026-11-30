package antigravity

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestAntigravityWhatEachLineSends(t *testing.T) {
	type sends struct {
		prompt     string
		reply      string
		call       string
		clean      string
		refused    string
		outsideAny string
	}
	for _, tc := range []struct {
		name      string
		set       func(g *transcriptRig, excluded string)
		elsewhere bool
		want      sends
	}{
		{name: "everything on", want: sends{
			prompt: "terma.user.message +text", reply: "terma.model_call; terma.assistant.message +text",
			call: "terma.model_call", clean: "terma.tool.result +result",
		}},
		{name: "prompts off", set: func(g *transcriptRig, _ string) { g.noPrompts = true }, want: sends{
			prompt: "terma.user.message", reply: "terma.model_call",
			call: "terma.model_call", clean: "terma.tool.result +result",
		}},
		{name: "tool content off", set: func(g *transcriptRig, _ string) { g.noToolContent = true }, want: sends{
			prompt: "terma.user.message +text", reply: "terma.model_call; terma.assistant.message +text",
			call: "terma.model_call",
		}},
		{name: "Antigravity not chosen", set: func(g *transcriptRig, _ string) { g.agents = []string{"codex"} }, want: sends{
			prompt: "terma.user.message", reply: "terma.model_call", call: "terma.model_call",
		}},
		{name: "a workspace not collected", set: func(g *transcriptRig, excluded string) { g.workspaces = []string{g.root, excluded} }, want: sends{
			prompt: "terma.user.message", reply: "terma.model_call", call: "terma.model_call",
		}},
		{name: "not the hook's own turn", elsewhere: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := excludedFile(t)
			g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
			if tc.set != nil {
				tc.set(g, filepath.Dir(file))
			}
			g.lines = []string{g.lines[0], callLine(1, `{"name":"run_command","args":{"CommandLine":"made-up"}}`), resultLine(2),
				callLine(3, readCall(file)), resultLine(4), replyLine(5), resultLine(6)}
			if tc.elsewhere {
				g.hook(preInvocation, begin("1"))
				other := hookruntest.InitRepo(t)
				g.admitted = append(g.admitted, other)
				g.write(len(g.lines))
				g.hookAt(stop, other, stopped)
			} else {
				g.write(1)
				g.hook(preInvocation, begin("1"))
				g.write(len(g.lines))
				g.hook(stop, stopped)
			}
			g.drain()
			if tc.elsewhere && g.lost() != 3 {
				t.Errorf("the other checkout passed %d calls, want the 3 it read", g.lost())
			}
			got := sends{
				prompt: lineSends(g.seen, 0), call: lineSends(g.seen, 1), clean: lineSends(g.seen, 2),
				refused: lineSends(g.seen, 4), reply: lineSends(g.seen, 5), outsideAny: lineSends(g.seen, 6),
			}
			if lineSends(g.seen, 3) != tc.want.call {
				t.Errorf("the refused batch's call line: %q, want %q", lineSends(g.seen, 3), tc.want.call)
			}
			if got != tc.want {
				t.Errorf("sent\n  %+v\nwant\n  %+v", got, tc.want)
			}
		})
	}
}

func lineSends(events []spool.Event, step int64) string {
	content := map[string]string{semconv.TermaMessageTextKey: "+text", semconv.GenAIToolCallResultKey: "+result"}
	var out []string
	for _, e := range events {
		if norm(e.Attrs[semconv.TermaStepIndexKey]) != norm(step) || e.Name == semconv.TermaSessionStartEvent {
			continue
		}
		cell := e.Name
		for _, k := range []string{semconv.TermaMessageTextKey, semconv.GenAIToolCallResultKey} {
			if _, ok := e.Attrs[k]; ok {
				cell += " " + content[k]
			}
		}
		out = append(out, cell)
	}
	return strings.Join(out, "; ")
}
