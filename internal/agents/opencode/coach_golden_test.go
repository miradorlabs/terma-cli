package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

type ocGolden struct {
	t    *testing.T
	dir  string
	now  time.Time
	step int
}

func newOCGolden(t *testing.T) *ocGolden {
	t.Helper()
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	return &ocGolden{t: t, dir: dir, now: time.Now()}
}

func (g *ocGolden) run(event string, fields map[string]any) string {
	g.t.Helper()
	g.step++
	fields["session_id"] = "ses_golden"
	if _, ok := fields["cwd"]; !ok {
		fields["cwd"] = "/repo"
	}
	payload, _ := json.Marshal(fields)
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: g.dir, Cwd: g.t.TempDir(), Getenv: func(string) string { return "" }, Now: g.now.Add(time.Duration(g.step) * time.Second),
		Stdout: out, Stdin: bytes.NewReader(payload)}
	if err := (Agent{}).Events()[event](context.Background(), env); err != nil {
		g.t.Fatal(err)
	}
	return out.String()
}

func (g *ocGolden) prompt(text string) string {
	fields := map[string]any{}
	if len(text) <= 64 && strings.HasPrefix(strings.TrimSpace(text), "terma ") {
		fields["prompt"] = text
	}
	return g.run(eventNotify, fields)
}

func (g *ocGolden) tool(name string, args map[string]any) string {
	return g.run(eventCoachTool, map[string]any{"tool": name, "call_id": "c" + strconv.Itoa(g.step), "args": args})
}

func (g *ocGolden) stop(reply string, active bool) string {
	return g.run(eventCoachStop, map[string]any{"reply": reply, "active": active})
}

func TestOpenCodeCoachGolden(t *testing.T) {
	t.Run("rules carry no habits and the third call checks in without naming one", func(t *testing.T) {
		g := newOCGolden(t)
		if got := g.prompt("add a retry to the upload client"); !strings.Contains(got, "Terma coach v") || strings.Contains(got, "Habits from people you follow") {
			t.Fatalf("rules = %q", got)
		}
		g.tool("bash", map[string]any{"command": "ls"})
		g.tool("bash", map[string]any{"command": "pwd"})
		got := g.tool("bash", map[string]any{"command": "cat go.mod"})
		if !strings.Contains(got, "> **Terma check-in:**") {
			t.Fatalf("bigturn = %q", got)
		}
	})
	t.Run("the stop backstop continues once per turn", func(t *testing.T) {
		g := newOCGolden(t)
		g.prompt("add a retry to the upload client")
		for i := range 3 {
			g.tool("bash", map[string]any{"command": "ls " + strconv.Itoa(i)})
		}
		if got := g.stop("Done.", false); !strings.Contains(got, "has none") {
			t.Fatalf("first stop = %q", got)
		}
		if got := g.stop("Done.", true); got != "" {
			t.Fatalf("second stop = %q", got)
		}
	})
	t.Run("an abort is an interrupt", func(t *testing.T) {
		g := newOCGolden(t)
		g.prompt("add a retry to the upload client")
		g.run(eventCoachInterrupt, map[string]any{})
		if got := g.prompt("no, only the download client"); !strings.Contains(got, "stopped your last turn") {
			t.Fatalf("after abort = %q", got)
		}
	})
	t.Run("a subagent is not coached", func(t *testing.T) {
		g := newOCGolden(t)
		g.prompt("add a retry to the upload client")
		for i := range 3 {
			if got := g.run(eventCoachTool, map[string]any{"tool": "bash", "parent_session_id": "ses_parent", "args": map[string]any{"command": "ls " + strconv.Itoa(i)}}); got != "" {
				t.Fatalf("subagent call printed %q", got)
			}
		}
	})
	for _, tc := range []struct {
		prompt string
		muted  bool
	}{{"terma snooze", true}, {"terma off", true}, {"what does typing terma off do in the docs?", false}} {
		t.Run("prompt "+tc.prompt, func(t *testing.T) {
			g := newOCGolden(t)
			g.prompt("start the session")
			g.prompt(tc.prompt)
			var got string
			for i := range 3 {
				got = g.tool("bash", map[string]any{"command": "ls " + strconv.Itoa(i)})
			}
			if (got == "") != tc.muted {
				t.Fatalf("muted = %v, want %v: %q", got == "", tc.muted, got)
			}
		})
	}
	for _, tc := range []struct {
		file, test string
		nudge      bool
	}{{"docs/pr-body.md", "", false}, {"internal/upload.go", "", true}, {"internal/upload.go", "go test ./internal/...", false}} {
		t.Run("untested edit to "+tc.file+" "+tc.test, func(t *testing.T) {
			g := newOCGolden(t)
			g.prompt("update the upload client")
			g.tool("edit", map[string]any{"filePath": "/repo/" + tc.file, "oldString": "a", "newString": "b"})
			if tc.test != "" {
				g.tool("bash", map[string]any{"command": tc.test})
			}
			g.stop("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)
			if got := strings.Contains(g.prompt("next thing please"), "without running a test"); got != tc.nudge {
				t.Fatalf("no-test nudge = %v, want %v", got, tc.nudge)
			}
		})
	}
}
