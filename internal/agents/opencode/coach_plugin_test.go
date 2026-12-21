package opencode

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

type pluginHook struct {
	event   string
	payload map[string]any
}

func runPluginV1(t *testing.T, script string) []pluginHook {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell hook")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	hook := filepath.Join(dir, "hook.sh")
	src := "#!/bin/sh\nprintf '%s %s\\n' \"$1\" \"$(cat)\" >> \"$0.log\"\n"
	if err := os.WriteFile(hook, []byte(src), 0o700); err != nil {
		t.Fatal(err)
	}
	plugin, err := renderPlugin(opencodeConfig{Version: 1, Endpoint: "http://127.0.0.1:43180", Signals: []string{"traces"}, HookCommand: []string{hook}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "terma.mjs")
	if err := os.WriteFile(path, plugin, 0o600); err != nil {
		t.Fatal(err)
	}
	driver := `
globalThis.fetch = async () => new Response("{}")
const mod = await import(process.argv[1])
const hooks = await mod.default.server({ directory: "/repoA", worktree: "/repoA" })
` + opencodeDriverHelpers + script + `
await new Promise((r) => setTimeout(r, 300))
await hooks.dispose()
`
	if out, err := exec.Command(node, "--input-type=module", "-e", driver, path).CombinedOutput(); err != nil {
		t.Fatalf("node: %v %s", err, out)
	}
	data, _ := os.ReadFile(hook + ".log")
	var got []pluginHook
	for line := range strings.Lines(string(data)) {
		event, payload, _ := strings.Cut(strings.TrimSpace(line), " ")
		h := pluginHook{event: event}
		if err := json.Unmarshal([]byte(payload), &h.payload); err != nil {
			t.Fatalf("%s payload %q: %v", event, payload, err)
		}
		got = append(got, h)
	}
	return got
}

func pluginHooks(hooks []pluginHook, event string) []map[string]any {
	var out []map[string]any
	for _, h := range hooks {
		if h.event == event {
			out = append(out, h.payload)
		}
	}
	return out
}

func TestOpenCodePluginSendsAFailedShellCommandsOutput(t *testing.T) {
	hooks := runPluginV1(t, `
await hooks.event(created("ses_x"))
const args = { command: "sh -c 'ls /nope; exit 3'" }
await hooks["tool.execute.before"]({ tool: "bash", sessionID: "ses_x", callID: "c1" }, { args })
await hooks["tool.execute.after"]({ tool: "bash", sessionID: "ses_x", callID: "c1", args }, { title: "t", output: "ls: /nope: No such file or directory\n" + "x".repeat(5000), metadata: { exit: 3 } })
await hooks["tool.execute.after"]({ tool: "bash", sessionID: "ses_x", callID: "c2", args }, { title: "t", output: "fine", metadata: { exit: 0 } })
`)
	tools := pluginHooks(hooks, eventCoachTool)
	if len(tools) != 2 {
		t.Fatalf("tool hooks = %v", hooks)
	}
	errText, _ := tools[0]["error"].(string)
	if tools[0]["failed"] != true || !strings.HasPrefix(errText, "ls: /nope: No such file or directory\n") || len(errText) > 2100 {
		t.Errorf("failed shell payload = %v", tools[0])
	}
	if _, ok := tools[1]["error"]; ok || tools[1]["failed"] != false {
		t.Errorf("successful shell payload = %v", tools[1])
	}
}

func TestOpenCodePluginForwardsACompactionToTheCoach(t *testing.T) {
	hooks := runPluginV1(t, `
await hooks.event(created("ses_x"))
await hooks.event(created("ses_child", "ses_x"))
await hooks.event({ event: { type: "session.compacted", properties: { sessionID: "ses_x" } } })
await hooks.event({ event: { type: "session.compacted", properties: { sessionID: "ses_child" } } })
`)
	got := pluginHooks(hooks, eventCoachCompact)
	if len(got) != 1 || got[0]["session_id"] != "ses_x" {
		t.Fatalf("compact hooks = %v", got)
	}
}

func TestOpenCodeCoachResendsTheGuideAfterCompaction(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	run := func(event string) string {
		t.Helper()
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: dir, Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(`{"session_id":"ses_1"}`)}
		if err := (Agent{}).Events()[event](t.Context(), env); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run(eventNotify); !strings.Contains(got, "Terma coach v8 is on") {
		t.Fatalf("first = %q", got)
	}
	if got := run(eventNotify); got != "" {
		t.Fatalf("second = %q", got)
	}
	run(eventCoachCompact)
	if got := run(eventNotify); !strings.Contains(got, "Terma coach v8 is on") {
		t.Fatalf("after compaction = %q", got)
	}
}
