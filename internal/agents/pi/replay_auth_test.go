package pi

import (
	"slices"
	"testing"
)

const authOK = `echo '{"Authorization":"Bearer from-cmd"}'` + "\n"

func baselinePosts(t *testing.T) []post {
	t.Helper()
	return replay(t, recording("1.6.1", "01-print-baseline.1"), replayOptions{}).Posts
}

func TestReplayAuthCommandSendsItsToken(t *testing.T) {
	t.Parallel()
	r := replay(t, recording("1.6.1", "01-print-baseline.1"), replayOptions{Auth: authOK})
	if len(r.Posts) == 0 || len(r.Spans) == 0 {
		t.Fatalf("posts %d, spans %d", len(r.Posts), len(r.Spans))
	}
	for _, p := range r.Posts {
		if p.Authorization != "Bearer from-cmd" {
			t.Errorf("%s sent %q", p.Path, p.Authorization)
		}
	}
	if r.AuthRuns < 1 || r.AuthRuns > 2 {
		t.Errorf("auth command ran %d times; one warm-up shared with the first batch, at most one more", r.AuthRuns)
	}
	if r.ExporterVersion != 2 {
		t.Errorf("exporter version %d", r.ExporterVersion)
	}
}

func TestReplayAuthCommandWithNoTokenSendsNothing(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]replayOptions{
		"empty object":          {Auth: "echo '{}'\n"},
		"no auth command":       {Auth: authOK, KeepHeaders: true, AuthRaw: "null"},
		"empty auth command":    {Auth: authOK, KeepHeaders: true, AuthRaw: "[]"},
		"auth command a string": {Auth: authOK, KeepHeaders: true, AuthRaw: `"terma"`},
		"auth command numbers":  {Auth: authOK, KeepHeaders: true, AuthRaw: "[1,2]"},
		"headers without auth":  {Auth: `echo '{"X-Other":"y"}'` + "\n"},
		"array":                 {Auth: "echo '[]'\n"},
		"non-string value":      {Auth: `echo '{"Authorization":1}'` + "\n"},
		"empty authorization":   {Auth: `echo '{"Authorization":""}'` + "\n"},
		"exit 1":                {Auth: "exit 1\n"},
		"not json":              {Auth: "echo nope\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := replay(t, recording("1.6.1", "01-print-baseline.1"), o)
			if len(r.Posts) != 0 {
				t.Fatalf("sent %d requests, first with %q", len(r.Posts), r.Posts[0].Authorization)
			}
			if r.Dropped == 0 {
				t.Error("nothing counted as dropped")
			}
		})
	}
}

func TestReplayAuthCommandRetriesATransientError(t *testing.T) {
	t.Parallel()
	script := `n=$(grep -c run "$(dirname "$0")/auth.runs")
if [ "$n" -le 1 ]; then exit 1; fi
` + authOK
	r := replay(t, recording("1.6.1", "01-print-baseline.1"), replayOptions{Auth: script})
	if len(r.Posts) == 0 {
		t.Fatal("a transient auth failure lost the batch")
	}
	for _, p := range r.Posts {
		if p.Authorization != "Bearer from-cmd" {
			t.Errorf("%s sent %q", p.Path, p.Authorization)
		}
	}
	if r.AuthRuns < 2 {
		t.Errorf("auth command ran %d times; the error was not retried", r.AuthRuns)
	}
}

func TestReplaySlowAuthCommandStaysInsideTheExitBudget(t *testing.T) {
	t.Parallel()
	r := replay(t, recording("1.6.1", "01-print-baseline.1"), replayOptions{Auth: "exec sleep 5\n"})
	if len(r.Posts) != 0 {
		t.Errorf("sent %d requests without a token", len(r.Posts))
	}
	if len(r.ShutdownMs) == 0 {
		t.Fatal("no session_shutdown ran")
	}
	if worst := slices.Max(r.ShutdownMs); worst >= 4000 {
		t.Errorf("session_shutdown took %.0f ms, past EXIT_MS", worst)
	}
}

func TestReplayUnauthorizedDropsTheWholeBatch(t *testing.T) {
	t.Parallel()
	base := baselinePosts(t)
	if len(base) < 2 || base[0].Path != "/v1/traces" || base[1].Path != "/v1/logs" {
		t.Fatalf("the baseline's first batch is not traces then logs: %+v", base)
	}
	r := replay(t, recording("1.6.1", "01-print-baseline.1"), replayOptions{Auth: authOK, Unauthorized: 1})
	if len(r.Posts) == 0 || r.Posts[0].Status != 401 {
		t.Fatalf("posts %+v", r.Posts)
	}
	if len(r.Posts) != len(base)-1 {
		t.Errorf("sent %d requests, want %d: the 401 should drop the rest of its batch", len(r.Posts), len(base)-1)
	}
	if r.AuthRuns < 2 && len(base) > 2 {
		t.Errorf("auth command ran %d times; the 401 did not clear the cached token", r.AuthRuns)
	}
}

func TestReplayReloadFromVersion1(t *testing.T) {
	t.Parallel()
	path := recording("1.6.1", "24-reload.1")
	lines := loadLines(t, path)
	r := replay(t, path, replayOptions{Auth: authOK, FromV1: true, SlowToken: "relay-token", SlowMs: 3000})
	eq(t, "session starts", len(r.hooks("pi-session-start")), 1)
	eq(t, "session ends", len(r.hooks("pi-session-end")), 1)
	eq(t, "prompts", len(r.records("pi.user_prompt")), 2)
	eq(t, "tools", len(r.tools()), len(events(lines, "tool_execution_end")))
	eq(t, "calls", len(r.calls()), len(events(lines, "turn_end")))
	eq(t, "exporter version", r.ExporterVersion, 2)
	if !r.HadPrev || !r.PrevDrained {
		t.Errorf("a version 1 send was in flight at the reload: %v; it drained: %v", r.HadPrev, r.PrevDrained)
	}
	var v1, v2 int
	for _, p := range r.Posts {
		switch p.Authorization {
		case "Bearer relay-token":
			v1++
		case "Bearer from-cmd":
			v2++
		default:
			t.Errorf("%s sent %q", p.Path, p.Authorization)
		}
	}
	if v1 == 0 || v2 == 0 {
		t.Errorf("version 1 sent %d, version 2 sent %d; want both", v1, v2)
	}
}
