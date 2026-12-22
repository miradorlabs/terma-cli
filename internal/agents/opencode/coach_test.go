package opencode

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestOpenCodeNotifyCarriesTheCoachOncePerSession(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	run := func(getenv func(string) string) string {
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: getenv, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(`{"session_id":"ses_1"}`)}
		if err := notify(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	on := func(string) string { return "" }
	off := func(k string) string {
		if k == coach.OffEnv {
			return "off"
		}
		return ""
	}
	if got := run(off); got != "" {
		t.Fatalf("coach off = %q", got)
	}
	if got := run(on); !strings.Contains(got, "Terma coach v8 is on") {
		t.Fatalf("first = %q", got)
	}
	if got := run(on); got != "" {
		t.Fatalf("second = %q", got)
	}
}

func TestOpenCodeCoachObservesErrorsUntilInjection(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	hookruntest.CoachOn(t, dir)
	run := func(event, payload string) string {
		t.Helper()
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: root, Spool: sp, Policy: hookruntest.Admitting(root), Getenv: func(string) string { return "" }, Stdout: out, Stdin: strings.NewReader(payload)}
		if err := (Agent{}).Events()[event](t.Context(), env); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	run(eventNotify, `{"session_id":"ses_1","turn_id":"msg_user"}`)
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 1 || evs[0].Attrs[semconv.TermaTurnIDKey] != "msg_user" {
		t.Fatalf("prompt nudges = %+v", evs)
	}
	for _, id := range []string{"a", "b", "c"} {
		got := run(eventCoachTool, `{"session_id":"ses_1","tool":"bash","call_id":"`+id+`","failed":true,"observe_only":true,"error":"exit 1"}`)
		if got != "" {
			t.Fatalf("error callback printed %q", got)
		}
	}
	if evs := hookruntest.Spooled(t, sp); len(evs) != 0 {
		t.Fatalf("error callback spooled %+v", evs)
	}
	got := run(eventCoachTool, `{"session_id":"ses_1","tool":"read","call_id":"d","turn_id":"msg_user"}`)
	if !strings.Contains(got, "has failed 3 times") {
		t.Fatalf("pending nudge = %q", got)
	}
	evs = hookruntest.Spooled(t, sp)
	if len(evs) == 0 {
		t.Fatal("no delivered nudge")
	}
	for _, ev := range evs {
		if ev.Attrs[semconv.TermaTurnIDKey] != "msg_user" {
			t.Fatalf("nudge = %+v", ev)
		}
	}
}

func TestOpenCodeHeadlessPromptLeavesCoachPending(t *testing.T) {
	const child = "TERMA_TEST_UNDER_OPENCODE_RUN"
	if os.Getenv(child) != "" {
		if got := newOCGolden(t).prompt("run task"); got != "" {
			t.Fatalf("headless coach = %q", got)
		}
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	opencode := filepath.Join(t.TempDir(), "opencode")
	if err := os.Symlink("/bin/sh", opencode); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(opencode, "-c", `"$0" -test.run='^TestOpenCodeHeadlessPromptLeavesCoachPending$' -test.v; exit $?`, os.Args[0], "run")
	cmd.Env = append(os.Environ(), child+"=1")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS") {
		t.Fatalf("under opencode run: %v\n%s", err, out)
	}
}
