package antigravity

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func overlongPrompt12() string {
	return `{"step_index":12,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T16:52:01Z","content":"` + strings.Repeat("x", antigravityLineLimit) + `"}`
}

func withOverlongTurn13(g *transcriptRig) []string {
	orig := g.lines
	g.lines = append(append([]string{}, orig[:12]...), overlongPrompt12(), orig[13], orig[14], orig[15], orig[16])
	return orig
}

func dropTurn13sPrompt(g *transcriptRig, orig []string) {
	g.lines = append(append([]string{}, orig[7:12]...), orig[13:17]...)
	g.write(len(g.lines))
}

func TestAntigravityExcludedTurnNeverLeavesAfterARewrite(t *testing.T) {
	for _, excludedStop := range []bool{true, false} {
		t.Run(map[bool]string{true: "stop where excluded", false: "no hook where excluded after the start"}[excludedStop], func(t *testing.T) {
			g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
			excluded := hookruntest.InitRepo(t)
			orig := withOverlongTurn13(g)
			check := func(stage, want string) {
				t.Helper()
				if s := g.calls(); s != want {
					t.Fatalf("%s: sent %q, want %q", stage, s, want)
				}
			}
			g.write(8)
			g.hook(preInvocation, begin("8"))
			g.write(12)
			g.hook(stop, stopped)
			check("turn 8", "step-9 turn-8,step-11 turn-8")

			g.write(13)
			g.hookAt(preInvocation, excluded, begin("13"))
			if got := g.drain(); len(got) != 0 {
				t.Fatalf("the excluded hook spooled %v", got)
			}
			g.write(17)
			dropTurn13sPrompt(g, orig)
			if excludedStop {
				g.hookAt(stop, excluded, stopped)
				if got := g.drain(); len(got) != 0 {
					t.Fatalf("the excluded Stop spooled %v", got)
				}
			}
			g.hook(postInvocation, invoked)
			check("stray PostInvocation", "")
			g.hook(stop, stopped)
			check("stray Stop", "")

			g.add(orig[17])
			g.hook(preInvocation, begin("18"))
			g.add(orig[18], orig[19])
			g.hook(stop, stopped)
			check("the next collected turn", "step-19 turn-18")
			for step := int64(12); step <= 16; step++ {
				if g.spoke(step) {
					t.Errorf("turn 13's step %d left", step)
				}
			}
			if !g.spoke(17) || !g.spoke(19) {
				t.Error("turn 18's prompt and reply did not leave")
			}
		})
	}
}

func TestAntigravityTurnWithAnUnreadPromptKeepsItsID(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	orig := withOverlongTurn13(g)
	g.write(8)
	g.hook(preInvocation, begin("8"))
	g.write(12)
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
		t.Fatalf("turn 8 sent %s", s)
	}
	g.write(13)
	g.hook(preInvocation, begin("13"))
	g.write(17)
	dropTurn13sPrompt(g, orig)
	g.hook(postInvocation, invoked)
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-14 turn-13,step-16 turn-13" {
		t.Fatalf("turn 13 sent %s", s)
	}
	g.add(orig[17])
	g.hook(preInvocation, begin("18"))
	g.add(orig[18], orig[19])
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-19 turn-18" {
		t.Fatalf("turn 18 sent %s", s)
	}
}

func TestAntigravityResumedConversationSendsOnlyTheTurnItSawBegin(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(18)
	g.hook(preInvocation, begin("18"))
	if s := g.calls(); s != "" {
		t.Fatalf("earlier turns sent %s", s)
	}
	g.write(20)
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-19 turn-18" {
		t.Fatalf("sent %s", s)
	}
	if n := g.lost(); n != 0 {
		t.Fatalf("counted %d lost for the turns before terma watched", n)
	}
}

func TestAntigravityCancelledCallNeverLeavesPastAnExcludedTurn(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	excluded := hookruntest.InitRepo(t)
	g.write(18)
	g.hook(preInvocation, begin("18"))
	g.write(21)
	g.add(userInput21)
	g.drain()
	g.hookAt(preInvocation, excluded, begin("22"))
	g.add(call22)
	g.hookAt(stop, excluded, stopped)
	if got := g.drain(); len(got) != 0 {
		t.Fatalf("the excluded hooks spooled %v", got)
	}
	g.add(userInput23)
	g.hook(preInvocation, begin("24"))
	if s := g.calls(); s != "" {
		t.Fatalf("the next collected turn's start sent %s", s)
	}
	g.add(call24)
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-24 turn-24" {
		t.Fatalf("sent %s", s)
	}
	if g.spoke(19) || g.spoke(21) || !g.spoke(17) || !g.spoke(23) {
		t.Errorf("spoke 19 %v, 21 %v, 17 %v, 23 %v", g.spoke(19), g.spoke(21), g.spoke(17), g.spoke(23))
	}
}

func TestAntigravityTurnBegunElsewhereSendsNothingHere(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	second := hookruntest.InitRepo(t)
	g.admitted = append(g.admitted, second)
	g.write(18)
	g.hook(preInvocation, begin("18"))
	g.write(21)
	g.hookAt(stop, second, stopped)
	if s := g.calls(); s != "" {
		t.Fatalf("a hook in another checkout sent %s", s)
	}
	if n := g.lost(); n != 1 {
		t.Fatalf("counted %d lost, want turn 18's call", n)
	}
	g.add(userInput21)
	g.hookAt(preInvocation, second, begin("22"))
	g.add(call22)
	g.hookAt(stop, second, stopped)
	calls := g.drain()[semconv.TermaModelCallEvent]
	if len(calls) != 1 || calls[0].Attrs[semconv.TermaModelCallIDKey] != "step-22" || calls[0].Attrs[semconv.TermaTurnIDKey] != "turn-22" ||
		!strings.HasSuffix(calls[0].Repository.Origin, filepath.Base(second)) {
		t.Fatalf("the second checkout sent %v", calls)
	}
	g.add(strings.Replace(call22, `"step_index":22`, `"step_index":23`, 1))
	g.hook(stop, stopped)
	if s := g.calls(); s != "" {
		t.Fatalf("the first checkout sent %s of a turn begun in the second", s)
	}
	if g.spoke(19) {
		t.Error("turn 18's reply left from another checkout")
	}
	for _, e := range g.seen {
		if e.Name == semconv.TermaUserMessageEvent && e.Attrs[semconv.TermaMessageIDKey] == "step-21" && !strings.HasSuffix(e.Repository.Origin, filepath.Base(second)) {
			t.Errorf("turn 22's prompt left under %s", e.Repository.Origin)
		}
	}
}

func TestAntigravityTurnEndsAtAHookWhereThePolicyCollectsNothing(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	excluded := hookruntest.InitRepo(t)
	g.write(8)
	g.hook(preInvocation, begin("8"))
	g.write(10)
	g.drain()
	g.hookAt(postToolUse, excluded, `"stepIdx":10,"toolCall":{"name":"edit_file","args":{}}`)
	if got := g.drain(); len(got) != 0 {
		t.Fatalf("the excluded hook spooled %v", got)
	}
	g.write(12)
	g.hook(postInvocation, invoked)
	g.hook(stop, stopped)
	if s := g.calls(); s != "" {
		t.Fatalf("the rest of the turn sent %s", s)
	}
	if n := g.lost(); n != 2 {
		t.Fatalf("counted %d lost, want steps 9 and 11", n)
	}
	if g.spoke(10) || g.spoke(11) {
		t.Error("the rest of the turn's result or reply left")
	}
}

func TestAntigravityCallNeverGoesInAnotherSignInsLane(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	first := g.sp
	g.write(18)
	g.hook(preInvocation, begin("18"))
	g.drain()
	g.write(21)
	otherDir := t.TempDir()
	other, err := spool.Open(otherDir)
	if err != nil {
		t.Fatal(err)
	}
	other.Bind("fedcba9876543210")
	g.sp = other
	g.hook(stop, stopped)
	otherSpooled := hookruntest.Spooled(t, other)
	if got := hookruntest.Named(otherSpooled, semconv.TermaModelCallEvent); len(got) != 0 {
		t.Fatalf("turn 18's call went in another sign-in's lane: %v", got)
	}
	for _, kind := range []string{semconv.TermaAssistantMessageEvent, semconv.TermaToolResultEvent, semconv.TermaUserMessageEvent} {
		if got := hookruntest.Named(otherSpooled, kind); len(got) != 0 {
			t.Fatalf("turn 18's content went in another sign-in's lane: %v", got)
		}
	}
	if l, _ := spool.ReadLosses(otherDir, time.Now()); l.Counts[sendas.LostTurnEnded] != 1 {
		t.Fatalf("the other lane counted %v", l.Counts)
	}
	g.sp = first
	g.hook(stop, stopped)
	if s := g.calls(); s != "" {
		t.Fatalf("turn 18's call went later in its own lane: %s", s)
	}
	if g.spoke(19) {
		t.Fatal("turn 18's reply went later in its own lane")
	}
}

func TestAntigravityCallsGoOnceUnderTheLock(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(8)
	g.hook(preInvocation, begin("8"))
	g.write(12)
	state := filepath.Join(g.stateDir, antigravityCallDir, hookrun.EvidenceID(g.id)+".json")
	before, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := flock.Lock(context.Background(), state+".lock")
	if err != nil {
		t.Fatal(err)
	}
	env := g.env(g.root, stopped)
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	read := captureAntigravityCalls(ctx, env, r, &antigravityHookInput{ConversationID: g.id, TranscriptPath: g.transcript})
	cancel()
	if after, _ := os.ReadFile(state); read || !bytes.Equal(after, before) {
		t.Fatalf("read %v under a held lock; state %s, was %s", read, after, before)
	}
	if s := g.calls(); s != "" {
		t.Fatalf("sent %s under a held lock", s)
	}
	unlock()
	g.hook(stop, stopped)
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
		t.Fatalf("after the lock, sent %s", s)
	}

	g.write(13)
	g.hook(preInvocation, begin("13"))
	g.write(17)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { errs <- stop(context.Background(), g.env(g.root, stopped)) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if s := g.calls(); s != "step-14 turn-13,step-16 turn-13" {
		t.Fatalf("hooks at once sent %s", s)
	}
}

type recordTrip struct {
	context.Context
	n    int
	trip func()
}

func (c *recordTrip) Err() error {
	if c.n--; c.n == 0 {
		c.trip()
	}
	return c.Context.Err()
}

func TestAntigravityRecordIsReadAgainBeforeEachSend(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(8)
	g.hook(preInvocation, begin("8"))
	g.write(17)
	env := g.env(g.root, stopped)
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx := &recordTrip{Context: context.Background(), n: 7, trip: func() {
		beginAntigravityTurn(env, r, &antigravityHookInput{ConversationID: g.id, InitialNumSteps: []byte("13")})
	}}
	captureAntigravityCalls(ctx, env, r, &antigravityHookInput{ConversationID: g.id, TranscriptPath: g.transcript})
	if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
		t.Fatalf("sent %s", s)
	}
	if n := g.lost(); n != 2 {
		t.Fatalf("counted %d lost, want steps 14 and 16", n)
	}
}

func TestAntigravityNoTurnRecordSendsNothing(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(7)
	g.hook(postInvocation, invoked)
	g.hook(stop, stopped)
	if s := g.calls(); s != "" {
		t.Fatalf("sent %s with no turn begun", s)
	}

	g.write(8)
	g.hook(preInvocation, begin("8"))
	g.write(12)
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
		t.Fatalf("turn 8 sent %s", s)
	}
	g.write(13)
	g.hook(preInvocation, `"invocationNum":0`)
	g.write(17)
	g.hook(postInvocation, invoked)
	g.hook(stop, stopped)
	if s := g.calls(); s != "" {
		t.Fatalf("a turn with no step sent %s", s)
	}
}

func TestAntigravityPromptJoinedMidTurnKeepsTheTurn(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(8)
	g.hook(preInvocation, begin("8"))
	joined := strings.Replace(g.lines[7], `"step_index":7`, `"step_index":10`, 1)
	g.lines = append(g.lines[:10:10], joined, g.lines[11])
	g.write(len(g.lines))
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
		t.Fatalf("sent %s", s)
	}
}

func TestAntigravityStopEndsTheTurn(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(8)
	g.hook(preInvocation, begin("8"))
	g.write(12)
	g.hook(stop, stopped)
	if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
		t.Fatalf("turn 8 sent %s", s)
	}
	g.write(17)
	g.hook(postToolUse, `"stepIdx":15,"toolCall":{"name":"read_file","args":{}}`)
	g.hook(postInvocation, invoked)
	g.hook(stop, stopped)
	if s := g.calls(); s != "" {
		t.Fatalf("turn 13, which no hook saw begin, sent %s", s)
	}
	if n := g.lost(); n != 2 {
		t.Errorf("counted %d lost, want turn 13's two calls", n)
	}
}

func TestAntigravityUnreadablePayloadEndsTheTurn(t *testing.T) {
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	g.write(8)
	g.hook(preInvocation, begin("8"))
	g.write(12)
	g.hook(postInvocation, invoked)
	if s := g.calls(); s != "step-9 turn-8,step-11 turn-8" {
		t.Fatalf("turn 8 sent %s", s)
	}
	t.Setenv(antigravityConversationEnv, g.id)
	env := g.env(g.root, begin("13"))
	env.Stdin = strings.NewReader(`{"conversationId":"` + g.id + `","initialNumSteps":13,"invocationNum":0,"lastUserInput":"` + strings.Repeat("x", hookrun.MaxInput) + `"}`)
	if err := preInvocation(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	g.write(17)
	g.hook(postInvocation, invoked)
	g.hook(stop, stopped)
	if s := g.calls(); s != "" {
		t.Fatalf("turn 13, whose first hook terma could not read, sent %s", s)
	}
}
