package antigravity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type acpRig struct {
	*transcriptRig
	db     string
	events []spool.Event
}

func newACPRig(t *testing.T) *acpRig {
	t.Helper()
	g := newTranscriptRig(t, turnsConversation, "transcript_turns.jsonl")
	appData := filepath.Join(t.TempDir(), t3AppDataDir)
	g.transcript = filepath.Join(appData, "brain", g.id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(g.transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.go", "b.go", "c.go"} {
		hookruntest.WriteFile(t, g.root, name, "made-up\n")
	}
	g.lines = nil
	a := &acpRig{transcriptRig: g, db: filepath.Join(appData, "conversations", g.id+".db")}
	a.run(preInvocation, `"invocationNum":1,"initialNumSteps":0`)
	g.add(acpPrompt(0))
	return a
}

func (a *acpRig) runAt(h func(context.Context, hookrun.Env) error, cwd, extra string) {
	a.t.Helper()
	transcript := a.transcript
	a.transcript = a.db
	defer func() { a.transcript = transcript }()
	a.hookAt(h, cwd, extra)
}

func (a *acpRig) run(h func(context.Context, hookrun.Env) error, extra string) {
	a.t.Helper()
	a.runAt(h, a.root, extra)
}

func (a *acpRig) spooled() []spool.Event {
	a.t.Helper()
	a.events = append(a.events, hookruntest.Spooled(a.t, a.sp)...)
	return a.events
}

func (a *acpRig) want(calls, touched string) {
	a.t.Helper()
	var gotCalls, gotTouched []string
	for _, e := range a.spooled() {
		id, _ := e.Attrs[semconv.GenAIToolCallIDKey].(string)
		turn, _ := e.Attrs[semconv.TermaTurnIDKey].(string)
		switch e.Name {
		case semconv.TermaToolCallEvent:
			name, _ := e.Attrs[semconv.GenAIToolNameKey].(string)
			gotCalls = append(gotCalls, name+"/"+id+"/"+turn+"/"+e.Attrs[semconv.TermaOperationStatusKey].(string))
			if args, ok := e.Attrs[semconv.GenAIToolCallArgumentsKey].(map[string]any); !ok || len(args) == 0 {
				a.t.Errorf("%s went without its arguments", id)
			}
		case semconv.TermaFilesTouchedEvent:
			gotTouched = append(gotTouched, hookruntest.Joined(e.Attrs[semconv.TermaFilesPathsKey])+"/"+id+"/"+turn)
		}
	}
	if got := strings.Join(gotCalls, " "); got != calls {
		a.t.Errorf("tool calls\n got %q\nwant %q", got, calls)
	}
	if got := strings.Join(gotTouched, " "); got != touched {
		a.t.Errorf("files touched\n got %q\nwant %q", got, touched)
	}
}

func (a *acpRig) commitCredited(name string) bool {
	a.t.Helper()
	ctx := context.Background()
	if _, err := gitx.Git(ctx, a.root, "add", name); err != nil {
		a.t.Fatal(err)
	}
	message := filepath.Join(a.t.TempDir(), "COMMIT_EDITMSG")
	if err := os.WriteFile(message, []byte("made-up commit\n"), 0o600); err != nil {
		a.t.Fatal(err)
	}
	if err := hookrun.PrepareCommitMsg(ctx, hookrun.Env{StateDir: a.stateDir, Now: time.Now(), Cwd: a.root, Policy: a.policy(), Args: []string{message, "message"}, Stdin: strings.NewReader(""), Spool: a.sp, Version: "test"}); err != nil {
		a.t.Fatal(err)
	}
	b, err := os.ReadFile(message)
	if err != nil {
		a.t.Fatal(err)
	}
	return strings.Contains(string(b), "Agent-Session-Id: "+a.id)
}

func (a *acpRig) waiting() int {
	a.t.Helper()
	b, err := os.ReadFile(filepath.Join(a.stateDir, antigravityCallDir, hookrun.EvidenceID(a.id)+".json"))
	if err != nil {
		a.t.Fatal(err)
	}
	var state antigravityCallState
	if err := json.Unmarshal(b, &state); err != nil {
		a.t.Fatal(err)
	}
	return len(state.DeferredCalls)
}

func (a *acpRig) edit(name string) string {
	return `{"name":"write_to_file","args":{"TargetFile":"` + hookruntest.InJSON(filepath.Join(a.root, name)) + `","CodeContent":"made-up secret"}}`
}

func (a *acpRig) finished(step int, name, failure string) string {
	return `"stepIdx":` + strconv.Itoa(step) + `,"error":"` + failure + `","toolCall":` + a.edit(name)
}

func acpPrompt(step int) string {
	return `{"step_index":` + strconv.Itoa(step) + `,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T16:51:40Z","content":"made-up"}`
}

func counted(n int, failure string) string {
	return `"stepIdx":` + strconv.Itoa(n) + `,"error":"` + failure + `"`
}

const (
	turnDone = `"invocationNum":1,"initialNumSteps":0`
	onlyA    = "write_to_file/step-2/turn-1/completed"
	aTouched = "a.go/step-2/turn-1"
	bothDone = onlyA + " write_to_file/step-3/turn-1/completed"
	bothWent = aTouched + " b.go/step-3/turn-1"
	bFailed  = onlyA + " write_to_file/step-3/turn-1/error"
)

func TestAntigravityACPBatchWaitsForEachOutcome(t *testing.T) {
	done := func(step int) string { return toolStepLine(step, "CODE_ACTION", "DONE", "") }
	failed := func(step int) string {
		return toolStepLine(step, "CODE_ACTION", "ERROR", `,"error":"permission denied"`)
	}
	for _, tc := range []struct {
		name           string
		rest           func(a *acpRig)
		calls, touched string
	}{
		{"denied in its own hook", func(a *acpRig) {
			a.run(postToolUse, a.finished(3, "b.go", "permission denied"))
			a.run(postInvocation, turnDone)
		}, bFailed, aTouched},
		{"denied in a hook without its call", func(a *acpRig) {
			a.run(postToolUse, counted(3, "permission denied"))
			a.run(postInvocation, turnDone)
		}, bFailed, aTouched},
		{"failed in the transcript", func(a *acpRig) {
			a.add(failed(3))
			a.run(postToolUse, counted(2, "disk full"))
			a.run(postInvocation, turnDone)
		}, bFailed, aTouched},
		{"never ran", func(a *acpRig) {
			a.add(replyLine(3))
			a.run(postInvocation, turnDone)
			a.run(stop, stopped)
		}, onlyA, aTouched},
		{"never ran before a notice", func(a *acpRig) {
			a.add(toolStepLine(3, "SYSTEM_MESSAGE", "DONE", ""), replyLine(4))
			a.run(postInvocation, turnDone)
		}, onlyA, aTouched},
		{"canceled", func(a *acpRig) {
			a.add(toolStepLine(3, "CODE_ACTION", "CANCELED", ""), replyLine(4))
			a.run(postInvocation, turnDone)
		}, onlyA, aTouched},
		{"done in its own hook", func(a *acpRig) {
			a.run(postToolUse, a.finished(3, "b.go", ""))
			a.add(done(3))
			a.run(postInvocation, turnDone)
		}, bothDone, bothWent},
		{"done in a hook without its call", func(a *acpRig) {
			a.add(done(3))
			a.run(postToolUse, counted(2, ""))
			a.run(postInvocation, turnDone)
		}, bothDone, bothWent},
		{"done after its hook without its call", func(a *acpRig) {
			a.run(postToolUse, counted(2, ""))
			a.add(done(3), replyLine(4))
			a.run(postInvocation, turnDone)
			a.run(stop, stopped)
		}, bothDone, bothWent},
		{"done by the end of the invocation", func(a *acpRig) {
			a.add(done(3))
			a.run(postInvocation, turnDone)
			a.run(stop, stopped)
		}, bothDone, bothWent},
		{"done by the stop", func(a *acpRig) {
			a.add(done(3))
			a.run(stop, stopped)
		}, bothDone, bothWent},
		{"failed by the end of the invocation", func(a *acpRig) {
			a.add(failed(3), replyLine(4))
			a.run(postInvocation, turnDone)
		}, bFailed, aTouched},
		{"done by the next prompt", func(a *acpRig) {
			a.add(done(3))
			a.run(preInvocation, `"invocationNum":2,"initialNumSteps":0`)
			a.add(acpPrompt(4), replyLine(5))
			a.run(postInvocation, turnDone)
		}, bothDone, bothWent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newACPRig(t)
			a.add(callLine(1, a.edit("a.go"), a.edit("b.go")), done(2))
			a.run(postToolUse, counted(1, ""))
			tc.rest(a)
			a.want(tc.calls, tc.touched)
		})
	}
}

func TestAntigravityACPNextPlannersCallIsNotTheOldBatchs(t *testing.T) {
	a := newACPRig(t)
	a.add(callLine(1, a.edit("a.go"), a.edit("b.go"), a.edit("b.go")), toolStepLine(2, "CODE_ACTION", "DONE", ""))
	a.run(postToolUse, counted(1, ""))
	a.add(callLine(3, `{"name":"run_command","args":{"CommandLine":"made-up"}}`), resultLine(4))
	a.run(postToolUse, counted(2, ""))
	a.run(postInvocation, turnDone)
	a.want(onlyA+" run_command/step-4/turn-1/completed", aTouched)
}

func TestAntigravityACPCounterIsNotAnotherCallsFailure(t *testing.T) {
	a := newACPRig(t)
	a.add(callLine(1, a.edit("a.go"), a.edit("b.go")))
	a.run(postToolUse, counted(1, ""))
	a.run(postToolUse, counted(2, "permission denied"))
	a.add(toolStepLine(2, "CODE_ACTION", "DONE", ""), toolStepLine(3, "CODE_ACTION", "ERROR", ""))
	a.run(postInvocation, turnDone)
	a.want(bFailed, aTouched)
}

func TestAntigravityACPDeferredCallPrecedesItsResult(t *testing.T) {
	a := newACPRig(t)
	command := `{"name":"run_command","args":{"CommandLine":"made-up"}}`
	a.add(callLine(1, a.edit("a.go"), command), toolStepLine(2, "CODE_ACTION", "DONE", ""))
	a.run(postToolUse, counted(1, ""))
	a.add(resultLine(3))
	a.run(postToolUse, counted(2, ""))
	a.want(onlyA+" run_command/step-3/turn-1/completed", aTouched)
	results := hookruntest.Named(a.events, semconv.TermaToolResultEvent)
	calls := hookruntest.Named(a.events, semconv.TermaToolCallEvent)
	if len(results) != 1 || len(calls) != 2 || !results[0].Time.After(calls[1].Time) {
		t.Errorf("results %+v do not follow calls %+v", results, calls)
	}
}

func TestAntigravityACPFailedSkillCallSendsNoSkill(t *testing.T) {
	a := newACPRig(t)
	skill := `{"name":"view_file","args":{"AbsolutePath":"` + hookruntest.InJSON(filepath.Join(a.root, ".agents", "skills", "made-up", "SKILL.md")) + `"}}`
	a.add(callLine(1, a.edit("a.go"), skill), toolStepLine(2, "CODE_ACTION", "DONE", ""))
	a.run(postToolUse, counted(1, ""))
	a.add(toolStepLine(3, "GENERIC", "ERROR", ""))
	a.run(postInvocation, turnDone)
	a.want(onlyA+" view_file/step-3/turn-1/error", aTouched)
	if got := hookruntest.Named(a.events, semconv.TermaSkillLoadedEvent); len(got) != 0 {
		t.Errorf("a failed call loaded %+v", got)
	}
}

func TestAntigravityACPDeferredCallStaysWithItsRepositoryAndOutOfState(t *testing.T) {
	a := newACPRig(t)
	excluded := hookruntest.InitRepo(t)
	a.add(callLine(1, a.edit("a.go"), a.edit("b.go")), toolStepLine(2, "CODE_ACTION", "DONE", ""))
	a.run(postToolUse, counted(1, ""))
	err := filepath.WalkDir(a.stateDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), "made-up secret") || strings.Contains(string(b), "b.go") {
			t.Errorf("%s holds the waiting call's arguments: %s", path, b)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	a.runAt(postToolUse, excluded, a.finished(3, "b.go", ""))
	a.add(toolStepLine(3, "CODE_ACTION", "DONE", ""))
	a.run(postInvocation, turnDone)
	a.want(onlyA, aTouched)
}

func TestAntigravityACPEarlierStateFileStillLoads(t *testing.T) {
	a := newACPRig(t)
	a.add(callLine(1, a.edit("a.go")), toolStepLine(2, "CODE_ACTION", "DONE", ""))
	a.run(postToolUse, counted(1, ""))
	path := filepath.Join(a.stateDir, antigravityCallDir, hookrun.EvidenceID(a.id)+".json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(b, &state); err != nil {
		t.Fatal(err)
	}
	delete(state, "step_barriers")
	delete(state, "deferred_calls")
	if b, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	a.add(callLine(3, a.edit("b.go")), toolStepLine(4, "CODE_ACTION", "DONE", ""))
	a.run(postInvocation, turnDone)
	a.want(onlyA+" write_to_file/step-4/turn-1/completed", aTouched+" b.go/step-4/turn-1")
}

func TestAntigravityACPSingleCallEndsInItsOwnHook(t *testing.T) {
	commit := `{"name":"run_command","args":{"CommandLine":"git commit -m made-up"}}`
	for _, tc := range []struct {
		name, failure, result string
		calls, touched        string
		credited              bool
	}{
		{"done", "", toolStepLine(2, "CODE_ACTION", "DONE", ""), onlyA, aTouched, true},
		{"refused", "permission denied", toolStepLine(2, "CODE_ACTION", "ERROR", `,"error":"permission denied"`), "write_to_file/step-2/turn-1/error", "", false},
		{"failed", "disk full", toolStepLine(2, "CODE_ACTION", "INVALID", ""), "write_to_file/step-2/turn-1/error", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newACPRig(t)
			a.add(callLine(1, a.edit("a.go")))
			a.run(postToolUse, counted(1, tc.failure))
			if got := a.commitCredited("a.go"); got != tc.credited {
				t.Errorf("commit credited = %v, want %v", got, tc.credited)
			}
			a.want(tc.calls, tc.touched)
			a.add(tc.result, callLine(3, commit))
			a.run(postToolUse, counted(2, ""))
			a.add(resultLine(4), replyLine(5))
			a.run(postInvocation, turnDone)
			a.run(stop, stopped)
			a.want(tc.calls+" run_command/step-4/turn-1/completed", tc.touched)
		})
	}
}

func TestAntigravityACPCounterIsNoEvidenceForAClosedBatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		call  string
	}{
		{"after a later response", []string{toolStepLine(3, "CODE_ACTION", "CANCELED", "")}, "step-5"},
		{"after a notice", []string{toolStepLine(3, "CODE_ACTION", "CANCELED", ""), toolStepLine(4, "SYSTEM_MESSAGE", "DONE", "")}, "step-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newACPRig(t)
			a.add(callLine(1, a.edit("a.go"), a.edit("b.go")), toolStepLine(2, "CODE_ACTION", "DONE", ""))
			a.run(postToolUse, counted(1, ""))
			if got := a.waiting(); got != 1 {
				t.Fatalf("%d batches waiting, want 1", got)
			}
			a.add(tc.lines...)
			a.add(callLine(len(a.lines), `{"name":"run_command","args":{"CommandLine":"made-up"}}`))
			a.run(postToolUse, counted(3, "exit status 1"))
			if got := a.waiting(); got != 0 {
				t.Errorf("%d batches still waiting after a later response", got)
			}
			a.run(postInvocation, turnDone)
			a.want(onlyA+" run_command/"+tc.call+"/turn-1/error", aTouched)
		})
	}
}

func TestAntigravityACPClosedBatchKeepsItsTranscriptOutcomes(t *testing.T) {
	a := newACPRig(t)
	a.add(callLine(1, a.edit("a.go"), a.edit("b.go")))
	a.run(postToolUse, counted(1, ""))
	a.add(toolStepLine(2, "CODE_ACTION", "DONE", ""), toolStepLine(3, "CODE_ACTION", "DONE", ""), callLine(4, a.edit("c.go")))
	a.run(postToolUse, counted(3, "permission denied"))
	a.run(postInvocation, turnDone)
	a.want(bothDone+" write_to_file/step-5/turn-1/error", bothWent)
}
