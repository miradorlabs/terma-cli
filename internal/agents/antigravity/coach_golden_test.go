package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

type agyGolden struct {
	t     *testing.T
	dir   string
	conv  string
	tr    string
	now   time.Time
	step  int
	calls int
}

func newAgyGolden(t *testing.T) *agyGolden {
	t.Helper()
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	conv := "c-golden"
	logs := filepath.Join(t.TempDir(), "brain", conv, ".system_generated", "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	tr := filepath.Join(logs, antigravityTranscriptName)
	if err := os.WriteFile(tr, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return &agyGolden{t: t, dir: dir, conv: conv, tr: tr, now: time.Now()}
}

func (g *agyGolden) run(h func(context.Context, hookrun.Env) error, fields map[string]any) string {
	g.t.Helper()
	g.step++
	fields["conversationId"], fields["transcriptPath"] = g.conv, g.tr
	payload, _ := json.Marshal(fields)
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: g.dir, Cwd: g.t.TempDir(), Getenv: func(string) string { return "" }, Now: g.now.Add(time.Duration(g.step) * time.Second),
		Stdout: out, Stdin: bytes.NewReader(payload)}
	if err := h(context.Background(), env); err != nil {
		g.t.Fatal(err)
	}
	return out.String()
}

func (g *agyGolden) prompt(text string) string {
	return g.injected(g.run(preInvocation, map[string]any{"invocationNum": 0, "lastUserInput": text}))
}

func (g *agyGolden) invoke() string {
	g.calls++
	return g.injected(g.run(preInvocation, map[string]any{"invocationNum": g.calls}))
}

func (g *agyGolden) injected(out string) string {
	var got antigravityInjection
	if json.Unmarshal([]byte(out), &got) != nil || len(got.InjectSteps) == 0 {
		return ""
	}
	return got.InjectSteps[0].SystemMessage.SystemMessage
}

func (g *agyGolden) tool(name string, args map[string]any) {
	g.run(postToolUse, map[string]any{"toolCall": map[string]any{"name": name, "args": args}, "error": ""})
}

func (g *agyGolden) reply(text string) {
	g.t.Helper()
	line, _ := json.Marshal(map[string]any{"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "content": text})
	f, err := os.OpenFile(g.tr, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		g.t.Fatal(err)
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

func (g *agyGolden) stop(reason string, continuing bool) string {
	var got antigravityContinue
	_ = json.Unmarshal([]byte(g.run(stop, map[string]any{"terminationReason": reason, "continuationActive": continuing, "executionNum": 0, "fullyIdle": true})), &got)
	if got.Decision != "continue" {
		return ""
	}
	return got.Reason
}

func TestAntigravityCoachGolden(t *testing.T) {
	t.Run("rules list habits and a big turn checks in naming one", func(t *testing.T) {
		g := newAgyGolden(t)
		if got := g.prompt("add a retry to the upload client"); !strings.Contains(got, "Habits from people you follow") {
			t.Fatalf("rules = %q", got)
		}
		for i := range 3 {
			g.tool("run_command", map[string]any{"CommandLine": "ls " + strconv.Itoa(i)})
		}
		got := g.invoke()
		if !strings.Contains(got, "> **Terma check-in:**") || !strings.Contains(got, "Followed habit: @theo normally") {
			t.Fatalf("bigturn = %q", got)
		}
	})
	t.Run("the stop backstop continues once per turn", func(t *testing.T) {
		g := newAgyGolden(t)
		g.prompt("add a retry to the upload client")
		for i := range 3 {
			g.tool("run_command", map[string]any{"CommandLine": "ls " + strconv.Itoa(i)})
		}
		g.invoke()
		g.reply("Done.")
		if got := g.stop("NO_TOOL_CALL", false); !strings.Contains(got, "has none") {
			t.Fatalf("first stop = %q", got)
		}
		if got := g.stop("NO_TOOL_CALL", true); got != "" {
			t.Fatalf("second stop = %q", got)
		}
	})
	t.Run("a cancel is an interrupt", func(t *testing.T) {
		g := newAgyGolden(t)
		g.prompt("add a retry to the upload client")
		if got := g.stop("USER_CANCELED", false); got != "" {
			t.Fatalf("cancel continued: %q", got)
		}
		if got := g.prompt("no, only the download client"); !strings.Contains(got, "stopped your last turn") {
			t.Fatalf("after cancel = %q", got)
		}
	})
	for _, tc := range []struct {
		prompt string
		muted  bool
	}{{"terma snooze", true}, {"terma off", true}, {"what does typing terma off do in the docs?", false}} {
		t.Run("prompt "+tc.prompt, func(t *testing.T) {
			g := newAgyGolden(t)
			g.prompt(tc.prompt)
			for i := range 3 {
				g.tool("run_command", map[string]any{"CommandLine": "ls " + strconv.Itoa(i)})
			}
			if got := g.invoke(); (got == "") != tc.muted {
				t.Fatalf("muted = %v, want %v: %q", got == "", tc.muted, got)
			}
		})
	}
	for _, tc := range []struct {
		path, test string
		nudge      bool
	}{{"/tmp/x/pr-body.md", "", false}, {"/tmp/x/upload.go", "", true}, {"/tmp/x/upload.go", "cd x && go test ./...", false}} {
		path, nudge := tc.path, tc.nudge
		t.Run("untested edit to "+filepath.Ext(path)+" "+tc.test, func(t *testing.T) {
			g := newAgyGolden(t)
			g.prompt("update the upload client")
			g.tool("write_to_file", map[string]any{"TargetFile": path, "CodeContent": "x"})
			if tc.test != "" {
				g.tool("run_command", map[string]any{"CommandLine": tc.test})
			}
			g.invoke()
			g.reply("Done.\n\n> **Terma check-in:** ok. Nothing to change.")
			g.stop("NO_TOOL_CALL", false)
			if got := strings.Contains(g.prompt("next thing please"), "without running a test"); got != nudge {
				t.Fatalf("no-test nudge = %v, want %v", got, nudge)
			}
		})
	}
}
