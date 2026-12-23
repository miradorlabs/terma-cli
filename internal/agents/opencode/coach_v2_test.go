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
)

const opencode2Driver = `
globalThis.fetch = async () => new Response("{}")
const mod = await import(process.argv[1])
const queue = []
let wake = null
const events = { [Symbol.asyncIterator]() { return { next: () => queue.length ? Promise.resolve({ value: queue.shift(), done: false }) : new Promise((r) => (wake = r)) } } }
const push = (e) => { if (wake) { const w = wake; wake = null; w({ value: e, done: false }) } else queue.push(e) }
const hooks = new Map()
const domain = (name) => ({ hook: async (hook, fn) => void hooks.set(name + "." + hook, fn) })
const rec = (id, parentID) => ({ id, parentID, location: { directory: "/repo" }, time: { created: 1000 } })
const ctx = {
  app: { name: "cli", version: "2.4.1" },
  location: { directory: "/repo" },
  event: { subscribe: () => events },
  session: { ...domain("session"), get: async ({ sessionID }) => rec(sessionID, sessionID === "ses_c" ? "ses_p" : undefined) },
  tool: domain("tool"),
}
const cleanup = await mod.default.setup(ctx)
const settle = () => new Promise((r) => setTimeout(r, 300))
let n = 0
const ev = (type, sessionID, data = {}) => push({ id: "evt_" + ++n, created: 1000 + n, type, location: { directory: "/repo" }, data: { sessionID, ...data } })
ev("session.created", "ses_p", { location: { directory: "/repo" } })
ev("session.created", "ses_c", { parentID: "ses_p", location: { directory: "/repo" } })
await settle()
await hooks.get("session.prompt")({ sessionID: "ses_p", messageID: "msg_0", prompt: { text: "terma coach snooze" } })
await hooks.get("session.prompt")({ sessionID: "ses_p", messageID: "msg_u", prompt: { text: "Please fix the login redirect" } })
await settle()
ev("session.inbox.delivered", "ses_p", { inboxID: "msg_u" })
ev("session.step.started", "ses_p", { assistantMessageID: "msg_a", started: 1100 })
await settle()
const out = {}
const call = async (sessionID, id, extra) => {
  const input = { tool: "shell", codemode: false, sessionID, messageID: "msg_a", id, input: { command: "go test ./..." }, ...extra }
  await hooks.get("tool.execute.after")(input)
  out[sessionID + ":" + id] = input.result?.content ?? null
}
await call("ses_p", "c1", { status: "completed", result: { output: { exitCode: 2, output: "--- FAIL" }, content: [{ type: "text", text: "FAIL" }], metadata: { exit: 2 } } })
await call("ses_p", "c2", { status: "error", error: { error: "Tool.Error", message: "File not found: notes.txt" } })
await call("ses_p", "c3", { status: "completed", codemode: true, result: { content: [{ type: "text", text: "ok" }], metadata: {} } })
await call("ses_c", "c4", { status: "completed", result: { content: [{ type: "text", text: "ok" }], metadata: {} } })
ev("session.compaction.started", "ses_p", { reason: "manual", inputID: "in_1" })
ev("session.compaction.failed", "ses_p", { reason: "manual", inputID: "in_1", error: { type: "provider", message: "overloaded" } })
ev("session.compaction.started", "ses_p", { reason: "auto", inputID: "in_2" })
ev("session.compaction.ended", "ses_p", { reason: "auto", inputID: "in_2", text: "## Objective", tokens: {} })
ev("session.compaction.ended", "ses_c", { reason: "auto", text: "## Objective", tokens: {} })
ev("session.text.ended", "ses_p", { assistantMessageID: "msg_a", ordinal: 0, text: "Done." })
ev("session.step.ended", "ses_p", { assistantMessageID: "msg_a", finish: "stop", cost: 0, tokens: {} })
ev("session.execution.succeeded", "ses_p")
ev("session.execution.interrupted", "ses_p", { reason: "user" })
await settle()
await cleanup()
const { execFileSync } = await import("node:child_process")
out.pgid = execFileSync("ps", ["-o", "pgid=", "-p", String(process.pid)]).toString().trim()
console.log(JSON.stringify(out))
process.exit(0)
`

func TestOpenCode2DeliversTheCoreInAToolResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell hook")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	hook := filepath.Join(dir, "hook.sh")
	script := `#!/bin/sh
case "$1" in
  opencode-notify|opencode-tool|opencode-compact|opencode-stop|opencode-interrupt) ;;
  *) exit 0 ;;
esac
printf '%s %s\n' "$1" "$(cat)" >> "$0.log"
if [ "$1" = opencode-tool ]; then ps -o pgid= -p $$ | tr -d ' ' > "$0.pgid"; printf 'Terma coach: the core'; fi
exit 0
`
	if err := os.WriteFile(hook, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	src, err := renderPlugin(opencodeConfig{Version: 1, Endpoint: "http://127.0.0.1:43180", Signals: []string{"traces"}, HookCommand: []string{hook}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "terma.mjs")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, err := exec.Command(node, "--input-type=module", "-e", opencode2Driver, path).Output()
	if err != nil {
		t.Fatalf("node: %v %s", err, stdout)
	}
	var contents map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &contents); err != nil {
		t.Fatalf("driver output %q: %v", stdout, err)
	}
	parts := func(key string) []map[string]string {
		var p []map[string]string
		_ = json.Unmarshal(contents[key], &p)
		return p
	}
	var mine string
	_ = json.Unmarshal(contents["pgid"], &mine)
	if theirs, err := os.ReadFile(hook + ".pgid"); err != nil || strings.TrimSpace(string(theirs)) == mine {
		t.Errorf("opencode-tool ran in process group %q, node's is %q (%v)", theirs, mine, err)
	}
	if got := parts("ses_p:c1"); len(got) != 2 || got[0]["text"] != "FAIL" || got[1]["text"] != "Terma coach: the core" {
		t.Errorf("coached tool result = %v", got)
	}
	for _, key := range []string{"ses_p:c3", "ses_c:c4"} {
		if got := parts(key); len(got) != 1 {
			t.Errorf("%s tool result = %v", key, got)
		}
	}
	data, err := os.ReadFile(hook + ".log")
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	payloads := map[string][]map[string]any{}
	for line := range strings.Lines(string(data)) {
		event, payload, _ := strings.Cut(strings.TrimSpace(line), " ")
		var p map[string]any
		if err := json.Unmarshal([]byte(payload), &p); err != nil {
			t.Fatalf("%s payload %q: %v", event, payload, err)
		}
		if p["session_id"] != "ses_p" {
			t.Errorf("%s for %v: a subagent is not coached", event, p["session_id"])
		}
		events = append(events, event)
		payloads[event] = append(payloads[event], p)
	}
	want := []string{eventNotify, eventCoachTool, eventCoachCompact}
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Fatalf("hooks = %v, want %v", events, want)
	}
	if p := payloads[eventNotify][0]; p["observe_only"] != true || p["prompt"] != "terma coach snooze" {
		t.Errorf("command notify = %v", p)
	}
	if p := payloads[eventCoachTool][0]; len(p) != 2 || p["cwd"] != "/repo" {
		t.Errorf("tool = %v", p)
	}
}
