package antigravity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

func (g *transcriptRig) callState() string {
	return filepath.Join(g.stateDir, antigravityCallDir, hookrun.EvidenceID(g.id)+".json")
}

func (g *transcriptRig) readCallState() antigravityCallState {
	g.t.Helper()
	b, err := os.ReadFile(g.callState())
	if err != nil {
		g.t.Fatal(err)
	}
	var s antigravityCallState
	if err := json.Unmarshal(b, &s); err != nil {
		g.t.Fatalf("calls state %q: %v", b, err)
	}
	return s
}

func TestAntigravityUnparsableCallStateSendsNothingAgain(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(8)
	g.hook(preInvocation, begin("8"))
	g.write(12)
	g.hook(postInvocation, invoked)
	if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
		t.Fatalf("turn 8 sent %s", s)
	}
	if err := os.WriteFile(g.callState(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.hook(postInvocation, invoked)
	if s := g.calls(); s != "" {
		t.Fatalf("with the state unreadable, sent %s again", s)
	}
	if n := g.lost(); n != 0 {
		t.Fatalf("counted %d lost with what was sent unknown", n)
	}
	if s := g.readCallState(); s.Step != 11 {
		t.Fatalf("the fresh state is at step %d, want 11", s.Step)
	}
	g.lines = g.lines[:12]
	g.add(strings.Replace(call22, `"step_index":22`, `"step_index":12`, 1))
	g.hook(stop, stopped)
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-12 turn-8" || g.lost() != 0 {
		t.Fatalf("after the fresh state, sent %q, lost %d", s, g.lost())
	}
}

func TestAntigravityStateBegunAgainSendsNothingOnDiskThen(t *testing.T) {
	for name, lose := range map[string]func(path string) error{
		"unparsable": func(path string) error { return os.WriteFile(path, []byte("{not json"), 0o600) },
		"removed":    os.Remove,
	} {
		for _, cut := range []bool{true, false} {
			t.Run(name+map[bool]string{true: ", read cut short", false: ""}[cut], func(t *testing.T) {
				g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
				g.write(8)
				g.hook(preInvocation, begin("8"))
				g.write(12)
				g.hook(postInvocation, invoked)
				if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
					t.Fatalf("turn 8 sent %s", s)
				}
				if err := lose(g.callState()); err != nil {
					t.Fatal(err)
				}
				if cut {
					g.readCut(9)
					if s := g.readCallState(); s.Offset != g.size(9) || s.Before != g.size(12) {
						t.Fatalf("saved %+v", s)
					}
				}
				g.hook(postInvocation, invoked)
				if s := g.calls(); s != "" || g.lost() != 0 {
					t.Fatalf("after the state was lost, sent %q, lost %d", s, g.lost())
				}
				g.lines = g.lines[:12]
				g.add(strings.Replace(call22, `"step_index":22`, `"step_index":12`, 1))
				g.hook(stop, stopped)
				g.hook(stop, stopped)
				if s := g.calls(); s != "step-12 turn-8" || g.lost() != 0 {
					t.Fatalf("the call after: sent %q, lost %d", s, g.lost())
				}
			})
		}
	}
}

type doneAfter struct {
	context.Context
	n int
}

func (c *doneAfter) Err() error {
	if c.n <= 0 {
		return context.DeadlineExceeded
	}
	c.n--
	return nil
}

func (g *transcriptRig) readCut(n int) {
	g.t.Helper()
	env := g.env(g.root, stopped)
	r, err := env.Repo(context.Background())
	if err != nil {
		g.t.Fatal(err)
	}
	conv := openAntigravityConversation(context.Background(), env, r, &antigravityHookInput{ConversationID: g.id, TranscriptPath: g.transcript})
	defer conv.close()
	conv.read(&doneAfter{Context: context.Background(), n: n})
}

func (g *transcriptRig) size(n int) int64 {
	var size int64
	for _, l := range g.lines[:n] {
		size += int64(len(fill(strings.TrimSuffix(l, "\n")) + "\n"))
	}
	return size
}

func TestAntigravityDeadlineStopsTheReadBeforeTheTurn(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(8)
	env := g.env(g.root, begin("8"))
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	beginAntigravityTurn(env, r, &antigravityHookInput{ConversationID: g.id, InitialNumSteps: []byte("8")})
	g.readCut(5)
	if s := g.calls(); s != "" {
		t.Fatalf("sent %s past the deadline", s)
	}
	if s := g.readCallState(); s.Offset != g.size(5) || s.Tail == "" || s.Step != 4 || s.Before != g.size(8) {
		t.Fatalf("saved %+v, want offset %d, step 4, before %d", s, g.size(5), g.size(8))
	}

	g.write(12)
	g.hook(postInvocation, invoked)
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
		t.Fatalf("the next hooks sent %s", s)
	}
	if n := g.lost(); n != 0 {
		t.Fatalf("counted %d lost of the turns before terma watched", n)
	}
	if s := g.readCallState(); s.Before != 0 {
		t.Fatalf("the boundary is still %d past it", s.Before)
	}
	g.write(17)
	g.hook(preInvocation, begin("18"))
	if n := g.lost(); n != 2 {
		t.Fatalf("counted %d lost, want turn 13's two calls", n)
	}
}

func TestAntigravitySlowFirstReadCountsALaterTurnsLoss(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(8)
	env := g.env(g.root, begin("8"))
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	beginAntigravityTurn(env, r, &antigravityHookInput{ConversationID: g.id, InitialNumSteps: []byte("8")})
	g.readCut(5)
	g.write(13)
	g.hook(preInvocation, begin("13"))
	if s := g.calls(); s != "" {
		t.Fatalf("sent %s", s)
	}
	if n := g.lost(); n != 2 {
		t.Fatalf("counted %d lost, want turn 8's two calls", n)
	}
}

func TestAntigravityRewriteWhileCatchingUpBeginsTheBoundaryAgain(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(13)
	env := g.env(g.root, begin("13"))
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	beginAntigravityTurn(env, r, &antigravityHookInput{ConversationID: g.id, InitialNumSteps: []byte("13")})
	g.readCut(5)
	g.write(17)
	g.lines = append([]string{}, g.lines[7:17]...)
	g.write(len(g.lines))
	g.hook(postInvocation, invoked)
	if s := g.calls(); s != "" || g.lost() != 0 {
		t.Fatalf("after the rewrite, sent %q, lost %d", s, g.lost())
	}
	if s := g.readCallState(); s.Before != 0 || s.Step != 16 {
		t.Fatalf("saved %+v, want the boundary passed at step 16", s)
	}
	g.add(strings.Replace(call22, `"step_index":22`, `"step_index":17`, 1))
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-17 turn-13" || g.lost() != 0 {
		t.Fatalf("the call after the rewrite: sent %q, lost %d", s, g.lost())
	}
}
