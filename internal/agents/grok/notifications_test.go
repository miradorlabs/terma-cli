package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type notifyRig struct {
	env  hookrun.Env
	root string
	out  *bytes.Buffer
	sp   *spool.Spool
}

func newNotifyRig(t *testing.T, notify bool) notifyRig {
	t.Helper()
	now := time.Now().UTC()
	root, stateDir, sp := hookruntest.Project(t)
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	out := &bytes.Buffer{}
	env := hookrun.Env{
		StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Getenv: hookruntest.Getenv(notify),
		Now: now, Stdout: out, Spool: sp, Policy: hookruntest.Admitting(root), Version: "test",
	}
	return notifyRig{env: env, root: root, out: out, sp: sp}
}

func (r notifyRig) seed(t *testing.T) {
	t.Helper()
	hookruntest.SeedInbox(t, r.env.StateDir, Agent{}.SourceSystem(), sessA, r.env.Account, r.env.Now)
}

func (r notifyRig) call(t *testing.T, payload map[string]any) {
	t.Helper()
	payload["session_id"] = sessA
	payload["cwd"] = r.root
	payload["hook_event_name"] = "PostToolUse"
	body, _ := json.Marshal(payload)
	env := r.env
	env.Stdin = bytes.NewReader(body)
	if err := postToolUse(context.Background(), env); err != nil {
		t.Fatal(err)
	}
}

func readFileCall() map[string]any {
	return map[string]any{
		"tool_name": "read_file", "tool_use_id": "call-r1",
		"tool_input":    map[string]any{"target_file": "README.md"},
		"tool_response": map[string]any{"type": "ReadFile", "FileContent": map[string]any{"content": "1→# app\n"}},
	}
}

func (r notifyRig) decoded(t *testing.T) string {
	t.Helper()
	var got notifyOutput
	if err := json.Unmarshal(r.out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, r.out.String())
	}
	if got.HookSpecificOutput.HookEventName != "PostToolUse" {
		t.Errorf("hookEventName = %q", got.HookSpecificOutput.HookEventName)
	}
	return got.HookSpecificOutput.AdditionalContext
}

func TestGrokPostToolUseShowsNotificationsOnce(t *testing.T) {
	r := newNotifyRig(t, true)
	r.seed(t)
	r.call(t, readFileCall())
	c := r.decoded(t)
	if !strings.Contains(c, "### **:: Terma**") || !strings.Contains(c, "ask_user_question") || !strings.Contains(c, grokWhen+" Then end only this reply") || strings.Contains(c, notifications.AnswerFirst) ||
		!strings.Contains(c, "<terma_data>\nTerma items:\n- [SCORE] Session score 71 (was 55): State the goal first\n- [ASK add_rule] Run the tests: run go test before finishing | Proposed change: Add a rule to run go test before finishing") {
		t.Errorf("model context = %q", c)
	}
	if strings.Count(r.out.String(), "\n") != 1 || strings.Contains(r.out.String(), "systemMessage") {
		t.Errorf("stdout = %q", r.out.String())
	}
	if events := hookruntest.Spooled(t, r.sp); len(events) != 0 {
		t.Errorf("read_file emitted telemetry: %s", hookruntest.Names(events))
	}
	r.out.Reset()
	r.call(t, readFileCall())
	if r.out.Len() != 0 {
		t.Errorf("printed again: %q", r.out.String())
	}
}

func TestGrokPostToolUsePrintsNothingWithoutADelivery(t *testing.T) {
	for _, c := range []struct {
		name   string
		notify bool
		seed   bool
	}{
		{"empty inbox", true, false},
		{"muted by TERMA_NOTIFICATIONS", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newNotifyRig(t, c.notify)
			if c.seed {
				r.seed(t)
			}
			r.call(t, readFileCall())
			r.call(t, readFileCall())
			if r.out.Len() != 0 {
				t.Errorf("printed %q", r.out.String())
			}
		})
	}
}

func TestGrokPostToolUseSkipsSubagentSessions(t *testing.T) {
	r := newNotifyRig(t, true)
	r.seed(t)
	call := readFileCall()
	call["subagentType"] = "general-purpose"
	r.call(t, call)
	if r.out.Len() != 0 {
		t.Errorf("subagent printed %q", r.out.String())
	}
	r.call(t, readFileCall())
	if r.out.Len() == 0 {
		t.Error("main session got nothing after a subagent call")
	}
}

func TestGrokPostToolUseEditKeepsTelemetryAndDelivers(t *testing.T) {
	r := newNotifyRig(t, true)
	r.seed(t)
	hookruntest.WriteFile(t, r.root, "a.txt", "hello\ngrok\n")
	path := filepath.Join(r.root, "a.txt")
	r.call(t, map[string]any{
		"tool_name": "search_replace", "tool_use_id": "call-e1",
		"tool_input":    map[string]any{"file_path": path, "old_string": "hello", "new_string": "hello\ngrok"},
		"tool_response": map[string]any{"type": "SearchReplace", "EditsApplied": map[string]any{"absolute_path": path}},
	})
	if c := r.decoded(t); !strings.Contains(c, "Session score 71") {
		t.Errorf("model context = %q", c)
	}
	touched := hookruntest.Named(hookruntest.Spooled(t, r.sp), semconv.TermaFilesTouchedEvent)
	if len(touched) != 1 || touched[0].Attrs[semconv.GenAIToolCallIDKey] != "call-e1" {
		t.Errorf("touched = %+v", touched)
	}
}

func TestGrokPostToolUseSubagentToolStillDelivers(t *testing.T) {
	r := newNotifyRig(t, true)
	r.seed(t)
	r.call(t, map[string]any{
		"tool_name": toolKillTask, "tool_use_id": "call-k1",
		"tool_input":    map[string]any{"task_id": sessC},
		"tool_response": map[string]any{"type": "KillTask", "Result": map[string]any{"task_id": sessC, "outcome": "killed"}},
	})
	if c := r.decoded(t); !strings.Contains(c, "Session score 71") {
		t.Errorf("model context = %q", c)
	}
}
