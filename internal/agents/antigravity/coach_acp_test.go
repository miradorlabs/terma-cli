package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type acpRun struct {
	t                              *testing.T
	root, stateDir, db, transcript string
	id                             string
	sp                             *spool.Spool
	lines                          []string
}

func newACPRun(t *testing.T) *acpRun {
	t.Helper()
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	const id = "c5fa2d72-58b6-45c8-b60c-70d2e4448a0d"
	appData := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", filepath.Base(t3Provider), t3AppDataDir)
	db := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	for _, dir := range []string{filepath.Dir(db), filepath.Dir(transcript)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	hookruntest.CoachOn(t, stateDir)
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	return &acpRun{t: t, root: root, stateDir: stateDir, db: db, transcript: transcript, id: id, sp: sp}
}

func (r *acpRun) run(h func(context.Context, hookrun.Env) error, body map[string]any) string {
	r.t.Helper()
	body["conversationId"], body["workspacePaths"], body["transcriptPath"] = r.id, []string{r.root}, r.db
	b, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: r.stateDir, Now: time.Now(), Cwd: r.root, Policy: hookruntest.Admitting(r.root), Getenv: func(string) string { return "" },
		Stdin: bytes.NewReader(b), Stdout: out, Spool: r.sp, Version: "test"}
	if err := h(r.t.Context(), env); err != nil {
		r.t.Fatal(err)
	}
	return out.String()
}

func (r *acpRun) add(step int, kind, content string) {
	r.t.Helper()
	r.lines = append(r.lines, fmt.Sprintf(`{"step_index":%d,"type":%q,"status":"DONE","created_at":"2026-11-28T10:%02d:00Z","content":%q}`, step, kind, step, content))
	if err := os.WriteFile(r.transcript, []byte(strings.Join(r.lines, "\n")+"\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func TestAntigravityCoachRepeatsTheGuideAfterACompaction(t *testing.T) {
	const guide = "Terma coach v8 is on"
	for kind, want := range map[string]bool{"COMPACTION": true, "GENERIC": false} {
		r := newACPRun(t)
		if err := notifications.SetNudges(r.stateDir, notifications.NudgesQuiet); err != nil {
			t.Fatal(err)
		}
		if got := r.run(preInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0}); !strings.Contains(got, guide) {
			t.Fatalf("first invocation = %q", got)
		}
		r.add(0, "USER_INPUT", "add a retry to the upload client")
		r.add(1, kind, "earlier work")
		r.add(2, "PLANNER_RESPONSE", "done")
		r.run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})
		if got := r.run(preInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 1}); strings.Contains(got, guide) != want {
			t.Errorf("%s: guide repeated = %v, want %v", kind, !want, want)
		}
		if got := r.run(preInvocation, map[string]any{"invocationNum": 3, "initialNumSteps": 1}); strings.Contains(got, guide) {
			t.Errorf("%s: guide repeated twice", kind)
		}
	}
}

func TestAntigravityACPCoachCountsEachUserTurnOnce(t *testing.T) {
	r := newACPRun(t)
	run, add, root := r.run, r.add, r.root
	edit := func(step int) {
		run(postToolUse, map[string]any{"stepIdx": step, "toolCall": map[string]any{"name": "write_to_file", "args": map[string]any{"TargetFile": filepath.Join(root, "a.go"), "CodeContent": fmt.Sprint(step)}}})
	}
	want := func(turn, calls int) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(r.stateDir, "coach", "sessions", "antigravity~"+r.id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var st struct {
			Turn  int `json:"turn"`
			Calls int `json:"turn_calls"`
			Edits int `json:"turn_edits"`
		}
		if err := json.Unmarshal(data, &st); err != nil {
			t.Fatal(err)
		}
		if st.Turn != turn || st.Calls != calls || st.Edits != calls {
			t.Fatalf("turn %d with %d calls and %d edits, want turn %d with %d edits", st.Turn, st.Calls, st.Edits, turn, calls)
		}
	}

	run(preInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})
	add(0, "USER_INPUT", "add a retry to the upload client")
	edit(1)
	want(1, 1)
	edit(2)
	want(1, 2)
	add(3, "PLANNER_RESPONSE", "done")
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})
	want(1, 2)

	run(preInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 1})
	add(4, "USER_INPUT", "now the download client")
	edit(5)
	want(2, 1)
	add(6, "PLANNER_RESPONSE", "done")
	run(postInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 1})
	want(2, 1)
}
