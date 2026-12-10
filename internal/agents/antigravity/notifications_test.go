package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

const notifyConversation = "6ac5e722-b53c-4798-8cc5-9d1d035b68da"

func notifyInvocation(t *testing.T, notify bool, seed string, extra string) []string {
	t.Helper()
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	if seed != "" {
		hookruntest.SeedInbox(t, stateDir, Agent{}.SourceSystem(), notifyConversation, seed, now)
	}
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	sp.Bind(hookruntest.NotifyAccount)
	var outs []string
	for range 2 {
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: stateDir, Now: now, Cwd: root, Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Getenv: hookruntest.Getenv(notify),
			Spool: sp, Stdin: strings.NewReader(antigravityPayload(root, "PreInvocation", extra)), Stdout: out, Version: "test"}
		if err := preInvocation(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		outs = append(outs, out.String())
	}
	return outs
}

func TestAntigravityInjectsTheCardsOnceAtATurnsFirstInvocation(t *testing.T) {
	outs := notifyInvocation(t, true, hookruntest.NotifyAccount, `"initialNumSteps":9,"invocationNum":0`)
	var got antigravityInjection
	if err := json.Unmarshal([]byte(outs[0]), &got); err != nil {
		t.Fatalf("%v: %q", err, outs[0])
	}
	if len(got.InjectSteps) != 1 || !strings.Contains(got.InjectSteps[0].SystemMessage.SystemMessage, "- [ASK add_rule] Run the tests: run go test before finishing | Proposed change: Add a rule to run go test before finishing") ||
		!strings.Contains(got.InjectSteps[0].SystemMessage.SystemMessage, "[SCORE] Session score 71 (was 55)") ||
		strings.Contains(got.InjectSteps[0].SystemMessage.SystemMessage, "AskUserQuestion") ||
		!strings.Contains(got.InjectSteps[0].SystemMessage.SystemMessage, "by ending your reply with a numbered list") {
		t.Errorf("injected %+v", got)
	}
	if outs[1] != "{}\n" {
		t.Errorf("the second invocation answered %q, want the plain ack", outs[1])
	}
}

func TestAntigravityAcksPlainlyWithoutNotifications(t *testing.T) {
	for _, c := range []struct {
		name, seed, extra string
		notify            bool
	}{
		{"muted by TERMA_NOTIFICATIONS", hookruntest.NotifyAccount, `"initialNumSteps":9,"invocationNum":0`, false},
		{"another account", "2222222222222222", `"initialNumSteps":9,"invocationNum":0`, true},
		{"no inbox", "", `"initialNumSteps":9,"invocationNum":0`, true},
		{"a later invocation", hookruntest.NotifyAccount, `"initialNumSteps":9,"invocationNum":2`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, out := range notifyInvocation(t, c.notify, c.seed, c.extra) {
				if out != "{}\n" {
					t.Errorf("answered %q", out)
				}
			}
		})
	}
}
