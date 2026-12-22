package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type scopeRun struct {
	t          *testing.T
	stateDir   string
	transcript string
	policyRoot string
}

func (r scopeRun) prompt(account, root, text string) []spool.Event {
	r.t.Helper()
	sp, err := hookruntest.OpenSpool(r.t.TempDir())
	if err != nil {
		r.t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"session_id": "sess-1", "transcript_path": r.transcript, "cwd": root, "prompt": text})
	env := hookrun.Env{StateDir: r.stateDir, Cwd: r.t.TempDir(), Now: time.Now(), Account: account, Spool: sp, Project: hookruntest.ProjectID,
		Policy: hookruntest.Admitting(r.policyRoot), Agents: []string{name}, ConsentForTool: agents.New(Agent{}).ConsentForTool,
		Getenv: func(string) string { return "" }, Stdout: &bytes.Buffer{}, Stdin: bytes.NewReader(body)}
	if err := userPromptSubmit(r.t.Context(), env); err != nil {
		r.t.Fatal(err)
	}
	var fails []spool.Event
	for _, e := range hookruntest.Named(hookruntest.Spooled(r.t, sp), semconv.TermaNudgeEvent) {
		if e.Attrs[semconv.TermaNudgeKindKey] == semconv.TermaNudgeKindFail {
			fails = append(fails, e)
		}
	}
	return fails
}

func (r scopeRun) fail(ids ...string) {
	r.t.Helper()
	for _, id := range ids {
		r.add(toolUse(id, "go test ./x"), toolResult(id, true))
	}
}

func (r scopeRun) add(lines ...string) {
	r.t.Helper()
	f, err := os.OpenFile(r.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		r.t.Fatal(err)
	}
}

func TestClaudeCoachReadsTheTranscriptOnlyFromWhereTheScopeBegan(t *testing.T) {
	excluded, collected := hookruntest.InitRepo(t), hookruntest.InitRepo(t)
	for _, tc := range []struct {
		name                      string
		firstAccount, firstRoot   string
		secondAccount, secondRoot string
		coachedFirst              bool
	}{
		{"another account", "acct-a", collected, "acct-b", collected, true},
		{"another repository", "acct-a", excluded, "acct-a", collected, true},
		{"the coach was off before", "acct-a", collected, "acct-b", collected, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := scopeRun{t: t, stateDir: t.TempDir(), transcript: writeTranscript(t, "{}"), policyRoot: collected}
			hookruntest.CoachOn(t, r.stateDir)
			if tc.coachedFirst {
				r.prompt(tc.firstAccount, tc.firstRoot, "start here")
			}
			r.fail("a1", "a2", "a3")
			if tc.coachedFirst {
				r.prompt(tc.firstAccount, tc.firstRoot, "carry on")
			}
			r.fail("a4", "a5", "a6")
			if got := r.prompt(tc.secondAccount, tc.secondRoot, "now this"); len(got) != 0 {
				t.Fatalf("earlier activity was reported: %+v", got)
			}
			r.fail("b1", "b2")
			if got := r.prompt(tc.secondAccount, tc.secondRoot, "still broken"); len(got) != 0 {
				t.Fatalf("two failures were reported with earlier ones: %+v", got)
			}
			r.fail("b3")
			got := r.prompt(tc.secondAccount, tc.secondRoot, "try again")
			if len(got) != 1 || hookruntest.Num(got[0].Attrs[semconv.TermaNudgeCountKey]) != 3 {
				t.Fatalf("three later failures were not reported once: %+v", got)
			}
		})
	}
}

func (r scopeRun) missingTranscript(account, root string) []spool.Event {
	r.t.Helper()
	away := r.transcript + ".away"
	if err := os.Rename(r.transcript, away); err != nil {
		r.t.Fatal(err)
	}
	got := r.prompt(account, root, "while it is away")
	if err := os.Rename(away, r.transcript); err != nil {
		r.t.Fatal(err)
	}
	return got
}

func TestClaudeCoachNeverRereadsATranscriptThatWentMissing(t *testing.T) {
	excluded, collected := hookruntest.InitRepo(t), hookruntest.InitRepo(t)
	t.Run("on arrival in another repository", func(t *testing.T) {
		r := scopeRun{t: t, stateDir: t.TempDir(), transcript: writeTranscript(t, "{}"), policyRoot: collected}
		hookruntest.CoachOn(t, r.stateDir)
		r.prompt("acct-a", excluded, "start here")
		r.fail("a1", "a2", "a3")
		got := r.missingTranscript("acct-a", collected)
		if got = append(got, r.prompt("acct-a", collected, "carry on")...); len(got) != 0 {
			t.Fatalf("the excluded repository's failures were reported: %+v", got)
		}
	})
	t.Run("after more calls than the coach remembers", func(t *testing.T) {
		r := scopeRun{t: t, stateDir: t.TempDir(), transcript: writeTranscript(t, "{}"), policyRoot: collected}
		hookruntest.CoachOn(t, r.stateDir)
		r.prompt("acct-a", collected, "start here")
		r.fail("a1")
		r.prompt("acct-a", collected, "carry on")
		for i := range 70 {
			id := "ok-" + strconv.Itoa(i)
			r.add(toolUse(id, "ls "+id), toolResult(id, false))
		}
		r.prompt("acct-a", collected, "keep going")
		r.fail("a2")
		got := r.missingTranscript("acct-a", collected)
		if got = append(got, r.prompt("acct-a", collected, "and again")...); len(got) != 0 {
			t.Fatalf("two failures were reported as three: %+v", got)
		}
	})
}

func TestCoachScanLeavesTheOffsetWhenTheTranscriptIsMissing(t *testing.T) {
	path := writeTranscript(t) + "-later"
	for _, offset := range []int64{coach.TranscriptEnd, 0, 4096} {
		if next, calls := scanCoachTranscript(path, offset); next != offset || len(calls) != 0 {
			t.Fatalf("offset %d moved to %d with %+v", offset, next, calls)
		}
	}
}

func (r scopeRun) hook(h func(context.Context, hookrun.Env) error, fields map[string]any) string {
	r.t.Helper()
	fields["session_id"], fields["transcript_path"], fields["cwd"] = "sess-1", r.transcript, r.policyRoot
	body, _ := json.Marshal(fields)
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: r.stateDir, Cwd: r.policyRoot, Now: time.Now(), Policy: hookruntest.Admitting(r.policyRoot), Project: hookruntest.ProjectID,
		Getenv: func(string) string { return "" }, Stdout: out, Stdin: bytes.NewReader(body)}
	if err := h(r.t.Context(), env); err != nil {
		r.t.Fatal(err)
	}
	return out.String()
}

func TestClaudeCoachIgnoresCallsThatNeverRan(t *testing.T) {
	const untested, failing = "without running a test", "has failed 3 times"
	refused := func(id, field string) string {
		return strings.Replace(toolResult(id, true), `{"type":"user"`, `{"type":"user",`+field, 1)
	}
	run := func(t *testing.T) scopeRun {
		r := scopeRun{t: t, stateDir: t.TempDir(), transcript: writeTranscript(t, "{}"), policyRoot: hookruntest.InitRepo(t)}
		hookruntest.CoachOn(t, r.stateDir)
		r.hook(userPromptSubmit, map[string]any{"prompt": "start here"})
		return r
	}
	for name, field := range map[string]string{"denied by the person": `"toolDenialKind":"user-rejected"`, "denied by a rule": `"permissionDecision":{"decision":"reject"}`} {
		t.Run(name, func(t *testing.T) {
			r := run(t)
			r.hook(postToolUse, map[string]any{"tool_name": "Edit", "tool_use_id": "e1", "tool_input": map[string]any{"file_path": "/r/a.go"}})
			for _, id := range []string{"d1", "d2", "d3"} {
				r.add(toolUse(id, "go test ./x"), refused(id, field))
			}
			r.hook(postToolUse, map[string]any{"tool_name": "Read", "tool_use_id": "r1", "tool_input": map[string]any{"file_path": "/r/a.go"}})
			r.hook(stop, map[string]any{})
			got := r.hook(userPromptSubmit, map[string]any{"prompt": "next thing"})
			if !strings.Contains(got, untested) || strings.Contains(got, failing) {
				t.Fatalf("got %q", got)
			}
		})
	}
	for name, tc := range map[string]struct {
		fields map[string]any
		want   bool
	}{
		"interrupted":   {map[string]any{"is_interrupt": true}, false},
		"in a subagent": {map[string]any{"agent_id": "agent-1"}, false},
		"failed":        {map[string]any{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r, got := run(t), ""
			for _, id := range []string{"i1", "i2", "i3"} {
				if tc.fields["agent_id"] == nil {
					r.add(toolUse(id, "go test ./x"), toolResult(id, true))
				}
				f := map[string]any{"tool_name": "Bash", "tool_use_id": id, "tool_input": map[string]any{"command": "go test ./x"}, "error": "boom"}
				for k, v := range tc.fields {
					f[k] = v
				}
				got += r.hook(postToolUseFailure, f)
			}
			got += r.hook(userPromptSubmit, map[string]any{"prompt": "next thing"})
			if strings.Contains(got, failing) != tc.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestClaudeCoachSeesADenialInTheFirstBatch(t *testing.T) {
	const untested = "without running a test"
	for name, tc := range map[string]struct {
		moved, denied, want bool
		command             string
	}{
		"edit denied, no transcript at the first prompt": {denied: true},
		"edit denied, first batch after a move":          {moved: true, denied: true},
		"edit applied, first batch after a move":         {moved: true, want: true},
		"test denied, then a real edit":                  {denied: true, command: "go test ./x", want: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := scopeRun{t: t, stateDir: t.TempDir(), transcript: writeTranscript(t, "{}"), policyRoot: hookruntest.InitRepo(t)}
			hookruntest.CoachOn(t, r.stateDir)
			if tc.moved {
				r.prompt("", hookruntest.InitRepo(t), "start here")
			} else {
				if err := os.Remove(r.transcript); err != nil {
					t.Fatal(err)
				}
				r.hook(userPromptSubmit, map[string]any{"prompt": "now this"})
				if err := os.WriteFile(r.transcript, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			tool, input := "Edit", map[string]any{"file_path": "/r/a.go"}
			if tc.command != "" {
				tool, input = "Bash", map[string]any{"command": tc.command}
			}
			raw, _ := json.Marshal(input)
			result := toolResult("c1", tc.denied)
			if tc.denied {
				result = strings.Replace(result, `{"type":"user"`, `{"type":"user","toolDenialKind":"user-rejected"`, 1)
			}
			r.add(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c1","name":"`+tool+`","input":`+string(raw)+`}]}}`, result)
			r.hook(postToolBatch, map[string]any{"tool_calls": []map[string]any{{"tool_name": tool, "tool_use_id": "c1", "tool_input": input}}})
			if tc.command != "" {
				r.hook(postToolUse, map[string]any{"tool_name": "Edit", "tool_use_id": "e1", "tool_input": map[string]any{"file_path": "/r/a.go"}})
			}
			r.hook(stop, map[string]any{})
			if got := r.hook(userPromptSubmit, map[string]any{"prompt": "next thing"}); strings.Contains(got, untested) != tc.want {
				t.Fatalf("untested-change nudge = %v, want %v: %q", !tc.want, tc.want, got)
			}
		})
	}
}

func TestCoachTailScanContinuesFromTheEnd(t *testing.T) {
	path := writeTranscript(t, toolUse("open", "sleep 9"), toolUse("a", "ls"), toolResult("a", false))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if next, calls := scanCoachTranscript(path, coach.TranscriptEnd); next != info.Size() || len(calls) != 1 {
		t.Fatalf("next = %d, want %d; calls = %+v", next, info.Size(), calls)
	}
}
