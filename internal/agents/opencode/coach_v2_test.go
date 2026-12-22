package opencode

import (
	"bytes"
	"encoding/json"
	"fmt"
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
await call("ses_p", "c1", { status: "completed", result: { output: { exitCode: 2, output: "--- FAIL: TestRedirect\n" + "x".repeat(5000) }, content: [{ type: "text", text: "FAIL" }], metadata: { exit: 2 } } })
const fail = (id, error) => {
  ev("session.tool.input.started", "ses_p", { assistantMessageID: "msg_a", id, name: "read" })
  ev("session.tool.called", "ses_p", { assistantMessageID: "msg_a", id, input: { path: "notes.txt" } })
  ev("session.tool.failed", "ses_p", { assistantMessageID: "msg_a", id, error })
}
fail("c2", { type: "tool.execution", message: "File not found: notes.txt" })
fail("c4", { type: "permission.rejected", message: "Permission denied: read" })
await settle()
await call("ses_p", "c2", { status: "error", error: { error: "Tool.Error", message: "File not found: notes.txt" } })
await call("ses_p", "c4", { status: "error", error: { error: "Tool.Error", message: "Unable to execute command" } })
await call("ses_c", "c3", { status: "completed", result: { content: [{ type: "text", text: "ok" }], metadata: {} } })
ev("session.compaction.started", "ses_p", { reason: "manual", inputID: "in_1" })
ev("session.compaction.failed", "ses_p", { reason: "manual", inputID: "in_1", error: { type: "provider", message: "overloaded" } })
ev("session.compaction.started", "ses_p", { reason: "auto", inputID: "in_2" })
ev("session.compaction.ended", "ses_p", { reason: "auto", text: "## Objective", tokens: {} })
ev("session.compaction.ended", "ses_p", { reason: "auto", inputID: "in_2", text: "## Objective", tokens: {} })
ev("session.compaction.ended", "ses_c", { reason: "auto", text: "## Objective", tokens: {} })
ev("session.text.ended", "ses_p", { assistantMessageID: "msg_a", ordinal: 0, text: "Done." })
ev("session.step.ended", "ses_p", { assistantMessageID: "msg_a", finish: "stop", cost: 0, tokens: {} })
ev("session.execution.succeeded", "ses_p")
ev("session.execution.interrupted", "ses_p", { reason: "shutdown" })
ev("session.execution.interrupted", "ses_p", { reason: "user" })
ev("session.execution.succeeded", "ses_c")
await settle()
await cleanup()
const { execFileSync } = await import("node:child_process")
out.pgid = execFileSync("ps", ["-o", "pgid=", "-p", String(process.pid)]).toString().trim()
console.log(JSON.stringify(out))
process.exit(0)
`

func TestOpenCode2DeliversCoaching(t *testing.T) {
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
  opencode-notify|opencode-tool|opencode-stop|opencode-interrupt|opencode-compact) ;;
  *) exit 0 ;;
esac
printf '%s %s\n' "$1" "$(cat)" >> "$0.log"
if [ "$1" = opencode-tool ]; then ps -o pgid= -p $$ | tr -d ' ' > "$0.pgid"; printf 'Terma coach: check in'; fi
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
	if got := parts("ses_p:c1"); len(got) != 2 || got[0]["text"] != "FAIL" || got[1]["text"] != "Terma coach: check in" {
		t.Errorf("coached tool result = %v", got)
	}
	if got := parts("ses_c:c3"); len(got) != 1 {
		t.Errorf("subagent tool result = %v", got)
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
	want := []string{eventNotify, eventNotify, eventCoachTool, eventCoachTool, eventCoachCompact, eventCoachStop, eventCoachStop, eventCoachInterrupt, eventCoachStop}
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Fatalf("hooks = %v, want %v", events, want)
	}
	if p := payloads[eventNotify][0]; p["observe_only"] != true || p["prompt"] != "terma coach snooze" {
		t.Errorf("command notify = %v", p)
	}
	if p := payloads[eventNotify][1]; p["observe_only"] != true || p["turn_id"] != "msg_u" || p["prompt"] != nil || p["prompt_hash"] == nil {
		t.Errorf("notify = %v", p)
	}
	if p := payloads[eventCoachTool][0]; p["failed"] != true || p["observe_only"] != nil || p["turn_id"] != "msg_u" || p["call_id"] != "msg_a:c1" || !strings.HasPrefix(fmt.Sprint(p["error"]), "--- FAIL: TestRedirect\n") || len(fmt.Sprint(p["error"])) > 2100 {
		t.Errorf("tool = %v", p)
	}
	if p := payloads[eventCoachTool][1]; p["failed"] != true || p["observe_only"] != true || p["error"] != "File not found: notes.txt" || p["call_id"] != "msg_a:c2" || p["turn_id"] != "msg_u" {
		t.Errorf("failed tool = %v", p)
	}
	if p := payloads[eventCoachStop]; p[0]["reply"] != "Done." || p[1]["reply"] != "" || p[2]["reply"] != "" {
		t.Errorf("stops = %v", p)
	}
}

func TestOpenCodeObserveOnlyNotifyTicksTheTurnAndDeliversNothing(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	run := func(event, payload string) string {
		t.Helper()
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: dir, Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
		if err := (Agent{}).Events()[event](t.Context(), env); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	for _, turn := range []string{"msg_1", "msg_2"} {
		if got := run(eventNotify, `{"session_id":"ses_1","turn_id":"`+turn+`","observe_only":true,"prompt_hash":"`+strings.Repeat("ab", 32)+`"}`); got != "" {
			t.Fatalf("observe-only notify printed %q", got)
		}
	}
	got := run(eventCoachTool, `{"session_id":"ses_1","tool":"read","call_id":"a","turn_id":"msg_2"}`)
	if !strings.Contains(got, "Terma coach v8 is on") || !strings.Contains(got, "nearly the same request") {
		t.Fatalf("next tool result = %q", got)
	}
}

func TestOpenCodeObserveOnlyNotifyStillRunsACommand(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	run := func(event, payload string) string {
		t.Helper()
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: dir, Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
		if err := (Agent{}).Events()[event](t.Context(), env); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run(eventNotify, `{"session_id":"ses_1","turn_id":"msg_1","observe_only":true,"prompt":"terma coach off"}`); got != "" {
		t.Fatalf("observe-only command printed %q", got)
	}
	if got := run(eventCoachTool, `{"session_id":"ses_1","tool":"read","call_id":"a","turn_id":"msg_1"}`); got != "" {
		t.Fatalf("coached after terma coach off: %q", got)
	}
}
