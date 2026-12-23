package opencode

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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

func TestOpenCodePluginCallsNoCoachHookAroundV1Tools(t *testing.T) {
	hooks := runPluginV1(t, `
await hooks.event(created("ses_x"))
const args = { command: "ls" }
await hooks["tool.execute.before"]?.({ tool: "bash", sessionID: "ses_x", callID: "c1" }, { args })
await hooks["tool.execute.after"]?.({ tool: "bash", sessionID: "ses_x", callID: "c1", args }, { title: "t", output: "ok", metadata: { exit: 1 } })
await hooks.event({ event: { type: "session.idle", properties: { sessionID: "ses_x" } } })
await hooks.event({ event: { type: "session.error", properties: { sessionID: "ses_x", error: { name: "MessageAbortedError" } } } })
`)
	for _, h := range hooks {
		if h.event == eventCoachTool || h.event == "opencode-stop" || h.event == "opencode-interrupt" {
			t.Errorf("coach hook %s %v", h.event, h.payload)
		}
	}
}
