package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
)

func selectedAgents(t *testing.T, start map[string]any) (selected, not []string) {
	t.Helper()
	list, ok := start["agents"].([]any)
	if !ok {
		t.Fatalf("start has no agents: %v", start)
	}
	for _, raw := range list {
		a := raw.(map[string]any)
		sel, ok := a["selected"].(bool)
		if !ok {
			t.Fatalf("agent without a selected bool: %v", a)
		}
		if sel {
			selected = append(selected, a["name"].(string))
		} else {
			not = append(not, a["name"].(string))
		}
	}
	return selected, not
}

func TestHistoryUploadHarnessOneAgent(t *testing.T) {
	fx := newHistoryFixture(t)
	out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--harness", "claude")
	if err != nil {
		t.Fatalf("exit = %v\n%s", err, out)
	}
	lines := streamLines(t, out)
	selected, not := selectedAgents(t, lines[0])
	if strings.Join(selected, ",") != "claude" || !strings.Contains(","+strings.Join(not, ",")+",", ",codex,") {
		t.Errorf("selected = %v, not selected = %v; want only claude selected", selected, not)
	}
	if plan := lineOf(t, lines, "plan"); plan["sessions"] != float64(1) {
		t.Errorf("plan.sessions = %v, want 1 (claude only)", plan["sessions"])
	}
	if got := sentSources(lines); strings.Join(got, ",") != "claude" {
		t.Errorf("sent = %v, want only claude", got)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if len(fx.received["project-b"]) != 0 {
		t.Errorf("codex history reached project-b: %d request(s)", len(fx.received["project-b"]))
	}
}

func TestHistoryUploadHarnessSeveralAgents(t *testing.T) {
	for _, args := range [][]string{
		{"--harness", "claude,codex"},
		{"--harness", " claude , codex "},
		{"--harness", "codex", "--harness", "claude"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			newHistoryFixture(t)
			out, _, err := termaRun{}.exec(t, append([]string{"history", "upload", "--json-stream"}, args...)...)
			if err != nil {
				t.Fatalf("exit = %v\n%s", err, out)
			}
			lines := streamLines(t, out)
			selected, _ := selectedAgents(t, lines[0])
			if strings.Join(selected, ",") != "claude,codex" {
				t.Errorf("selected = %v, want claude,codex in registry order", selected)
			}
			if plan := lineOf(t, lines, "plan"); plan["sessions"] != float64(2) {
				t.Errorf("plan.sessions = %v, want 2", plan["sessions"])
			}
		})
	}
}

func TestHistoryUploadHarnessUnknownStopsBeforeAnyRequest(t *testing.T) {
	cases := []string{
		"--harness=nope",
		"--harness=claude,nope",
		"--harness=nope,claude",
		"--harness=",
		"--harness=,",
		"--harness=claude,",
		"--harness=claude,,codex",
		"--harness=claude\nnope",
		"--harness=claude\n",
		"--harness=\"claude\"",
		"--harness=claude,\"codex",
		"--harness=claude'",
		"--harness=cla\x00ude",
		"--harness=claude\t",
	}
	for _, a := range testApp.agents.All() {
		if !testApp.agents.IsSupported(a.Name()) {
			cases = append(cases, "--harness="+a.Name())
			break
		}
	}
	for _, arg := range cases {
		t.Run(arg, func(t *testing.T) {
			fx := newHistoryFixture(t)
			calls := countHTTP(fx)
			out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", arg)
			if code, ok := exitCodeOf(err); !ok || code != 1 {
				t.Fatalf("exit = %v, want 1\n%s", err, out)
			}
			if got := streamTypes(streamLines(t, out)); got != "error" {
				t.Fatalf("lines = %q, want a single error\n%s", got, out)
			}
			if code, msg := lastError(t, out); code != historyErrUnknownHarness || !strings.Contains(msg, "--harness") {
				t.Errorf("error = (%q, %q), want unknown_harness naming --harness", code, msg)
			}
			if n := calls.Load(); n != 0 {
				t.Errorf("made %d HTTP request(s), want 0", n)
			}
		})
	}
}

func TestHistoryUploadWithoutHarnessIsUnchanged(t *testing.T) {
	newHistoryFixture(t)
	out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream")
	if err != nil {
		t.Fatalf("exit = %v\n%s", err, out)
	}
	lines := streamLines(t, out)
	selected, not := selectedAgents(t, lines[0])
	if len(not) != 0 || len(selected) == 0 {
		t.Errorf("selected = %v, not = %v; want every agent selected", selected, not)
	}
	if plan := lineOf(t, lines, "plan"); plan["sessions"] != float64(2) {
		t.Errorf("plan.sessions = %v, want 2 (claude and codex)", plan["sessions"])
	}
	if got := sentSources(lines); len(got) != 2 {
		t.Errorf("sent = %v, want both sessions", got)
	}
}

func TestHistoryUploadHarnessInTextDryRun(t *testing.T) {
	newHistoryFixture(t)
	out, _, err := termaRun{}.exec(t, "history", "upload", "--dry-run", "--harness", "codex")
	if err != nil {
		t.Fatalf("exit = %v\n%s", err, out)
	}
	if !strings.Contains(out, "project-b") || strings.Contains(out, "project-a") {
		t.Errorf("dry run with --harness codex should plan only project-b:\n%s", out)
	}
}

func TestHistoryUploadHarnessLeavesOutOtherAgentsStoredWork(t *testing.T) {
	fx := newHistoryFixture(t)
	const codexSession = "22222222-2222-2222-2222-222222222222"
	rs := history.NewRouteState(fx.account, config.DefaultProfile, "enr-b", "project-b")
	rs.MarkInProgress("codex", codexSession, time.Now().Add(-2*time.Hour), 3, 100, time.Time{})
	rs.MarkFailed("codex", "33333333-3333-3333-3333-333333333333", time.Now().Add(-3*time.Hour), "HTTP 400: rejected", 0)
	if err := history.SaveState(fx.stateDir, rs); err != nil {
		t.Fatal(err)
	}
	out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--retry-failed", "--harness", "claude")
	if err != nil {
		t.Fatalf("exit = %v\n%s", err, out)
	}
	lines := streamLines(t, out)
	plan := lineOf(t, lines, "plan")
	if plan["sessions"] != float64(1) || plan["resume_sessions"] != float64(0) {
		t.Errorf("plan = %v, want 1 claude session and no codex resume", plan)
	}
	if got := sentSources(lines); strings.Join(got, ",") != "claude" {
		t.Errorf("sent = %v, want only claude", got)
	}
	if strings.Contains(out, `"source_system":"codex"`) {
		t.Errorf("codex appears in the stream of a claude-only upload:\n%s", out)
	}
	fx.mu.Lock()
	reachedB := len(fx.received["project-b"])
	fx.mu.Unlock()
	if reachedB != 0 {
		t.Errorf("codex history reached project-b: %d request(s)", reachedB)
	}

	all, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--dry-run")
	if err != nil {
		t.Fatalf("exit = %v\n%s", err, all)
	}
	if !strings.Contains(all, "33333333-3333-3333-3333-333333333333") {
		t.Errorf("without --harness the stored codex failure should still be listed:\n%s", all)
	}
}

func TestHistoryUploadHarnessRepeatedFlagWithABadNameStops(t *testing.T) {
	fx := newHistoryFixture(t)
	calls := countHTTP(fx)
	out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--harness", "claude", "--harness", "codex\nnope")
	if code, ok := exitCodeOf(err); !ok || code != 1 {
		t.Fatalf("exit = %v, want 1\n%s", err, out)
	}
	if code, _ := lastError(t, out); code != historyErrUnknownHarness {
		t.Errorf("code = %q, want %q", code, historyErrUnknownHarness)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("made %d HTTP request(s), want 0", n)
	}
}
