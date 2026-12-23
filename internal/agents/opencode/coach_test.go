package opencode

import (
	"bytes"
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
)

const ocCore = "Terma coach v10 is observing"

func ocCoachRun(t *testing.T, dir, event, payload string, getenv func(string) string) string {
	t.Helper()
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: dir, Cwd: dir, Getenv: getenv, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
	if err := (Agent{}).Events()[event](t.Context(), env); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func ocOn(string) string { return "" }

func TestOpenCodeCoachDeliversTheCoreOnceAndAgainAfterCompaction(t *testing.T) {
	for _, event := range []string{eventNotify, eventCoachTool} {
		t.Run(event, func(t *testing.T) {
			dir := t.TempDir()
			hookruntest.CoachOn(t, dir)
			take := func() string { return ocCoachRun(t, dir, event, `{"session_id":"ses_1"}`, ocOn) }
			if got := take(); !strings.Contains(got, ocCore) {
				t.Fatalf("first = %q", got)
			}
			if got := take(); got != "" {
				t.Fatalf("second = %q", got)
			}
			ocCoachRun(t, dir, eventCoachCompact, `{"session_id":"ses_1"}`, ocOn)
			if got := take(); !strings.Contains(got, ocCore) {
				t.Fatalf("after compaction = %q", got)
			}
			if got := take(); got != "" {
				t.Fatalf("after re-delivery = %q", got)
			}
		})
	}
}

func TestOpenCodeCoachOffDeliversNothing(t *testing.T) {
	dir := t.TempDir()
	if got := ocCoachRun(t, dir, eventNotify, `{"session_id":"ses_1"}`, ocOn); got != "" {
		t.Fatalf("coach never turned on: %q", got)
	}
	hookruntest.CoachOn(t, dir)
	envOff := func(k string) string {
		if k == coach.OffEnv {
			return "off"
		}
		return ""
	}
	if got := ocCoachRun(t, dir, eventNotify, `{"session_id":"ses_1"}`, envOff); got != "" {
		t.Fatalf("TERMA_COACH=off = %q", got)
	}
	if got := ocCoachRun(t, dir, eventNotify, `{"session_id":"ses_1","prompt":"terma coach off"}`, ocOn); !strings.Contains(got, "Terma coach is off") {
		t.Fatalf("terma coach off = %q", got)
	}
	for _, event := range []string{eventNotify, eventCoachTool} {
		if got := ocCoachRun(t, dir, event, `{"session_id":"ses_1"}`, ocOn); got != "" {
			t.Fatalf("%s after terma coach off = %q", event, got)
		}
	}
}

func TestOpenCodeCoachSkipsSubagentsAndObserveOnlyPrompts(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	for _, event := range []string{eventNotify, eventCoachTool} {
		if got := ocCoachRun(t, dir, event, `{"session_id":"ses_c","parent_session_id":"ses_p"}`, ocOn); got != "" {
			t.Fatalf("%s for a subagent = %q", event, got)
		}
	}
	if got := ocCoachRun(t, dir, eventNotify, `{"session_id":"ses_1","observe_only":true}`, ocOn); got != "" {
		t.Fatalf("observe-only notify printed %q", got)
	}
	if got := ocCoachRun(t, dir, eventCoachTool, `{"session_id":"ses_1"}`, ocOn); !strings.Contains(got, ocCore) {
		t.Fatalf("an observe-only notify used up the core: %q", got)
	}
}

func TestOpenCodeObserveOnlyNotifyStillRunsACommand(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	if got := ocCoachRun(t, dir, eventNotify, `{"session_id":"ses_1","observe_only":true,"prompt":"terma coach off"}`, ocOn); got != "" {
		t.Fatalf("observe-only command printed %q", got)
	}
	if got := ocCoachRun(t, dir, eventCoachTool, `{"session_id":"ses_1"}`, ocOn); got != "" {
		t.Fatalf("coached after terma coach off: %q", got)
	}
}

func TestOpenCodeHeadlessRunIsNotCoached(t *testing.T) {
	const child = "TERMA_TEST_UNDER_OPENCODE_RUN"
	if os.Getenv(child) != "" {
		dir := t.TempDir()
		hookruntest.CoachOn(t, dir)
		if got := ocCoachRun(t, dir, eventNotify, `{"session_id":"ses_1"}`, ocOn); got != "" {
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
	cmd := exec.Command(opencode, "-c", `"$0" -test.run='^TestOpenCodeHeadlessRunIsNotCoached$' -test.v; exit $?`, os.Args[0], "run")
	cmd.Env = append(os.Environ(), child+"=1")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS") {
		t.Fatalf("under opencode run: %v\n%s", err, out)
	}
}

func TestOpenCodeGuideReachesAnOpenSession(t *testing.T) {
	for _, event := range []string{eventNotify, eventCoachTool} {
		t.Run(event, func(t *testing.T) {
			dir := t.TempDir()
			hookruntest.GuideReachesAnOpenSession(t, dir,
				func() string { return ocCoachRun(t, dir, event, `{"session_id":"ses_1"}`, ocOn) },
				func() string {
					return ocCoachRun(t, dir, event, `{"session_id":"ses_1","parent_session_id":"ses_p"}`, ocOn)
				})
		})
	}
}
