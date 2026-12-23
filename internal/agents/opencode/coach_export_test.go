package opencode

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const coachMarker = "COACH-MARKER-OC"

const coachExportV1 = `
const mod = await import(process.argv[1])
const hooks = await mod.default.server({ directory: "/repo", worktree: "/repo" })
const now = Date.now()
await hooks.event({ event: { type: "session.created", properties: { info: { id: "ses_k", directory: "/repo", version: "1.19.6", title: "t", time: { created: now - 1000 } } } } })
const prompt = { message: { id: "msg_u" }, parts: [{ type: "text", text: "run it" }] }
await hooks["chat.message"]({ sessionID: "ses_k" }, prompt)
await hooks.event({ event: { type: "message.part.updated", properties: { part: { id: "prt_c1", sessionID: "ses_k", messageID: "msg_a", callID: "c1", type: "tool", tool: "bash", state: { status: "completed", input: { command: "ls" }, output: "ok", title: "bash", metadata: { exit: 0 }, time: { start: now - 20, end: now - 10 } } } } } })
await hooks.event({ event: { type: "message.updated", properties: { info: { id: "msg_a", sessionID: "ses_k", role: "assistant", parentID: "msg_u", modelID: "m1", time: { created: now - 30, completed: now } } } } })
await new Promise((r) => setTimeout(r, 300))
await hooks.dispose()
console.log(JSON.stringify(prompt.parts.map((p) => p.text).join("\n")))
`

const coachExportV2 = `
const mod = await import(process.argv[1])
const queue = []
let wake = null
const events = { [Symbol.asyncIterator]() { return { next: () => queue.length ? Promise.resolve({ value: queue.shift(), done: false }) : new Promise((r) => (wake = r)) } } }
const push = (e) => { if (wake) { const w = wake; wake = null; w({ value: e, done: false }) } else queue.push(e) }
const hooks = new Map()
const domain = (name) => ({ hook: async (hook, fn) => void hooks.set(name + "." + hook, fn) })
const ctx = {
  app: { name: "cli", version: "2.4.1" },
  location: { directory: "/repo" },
  event: { subscribe: () => events },
  session: { ...domain("session"), get: async ({ sessionID }) => ({ id: sessionID, location: { directory: "/repo" }, time: { created: 1000 } }) },
  tool: domain("tool"),
}
const cleanup = await mod.default.setup(ctx)
const settle = () => new Promise((r) => setTimeout(r, 300))
let n = 0
const ev = (type, data = {}) => push({ id: "evt_" + ++n, created: 1000 + n, type, location: { directory: "/repo" }, data: { sessionID: "ses_k", ...data } })
ev("session.created", { location: { directory: "/repo" } })
await settle()
await hooks.get("session.prompt")({ sessionID: "ses_k", messageID: "msg_u", prompt: { text: "run it" } })
ev("session.inbox.delivered", { inboxID: "msg_u" })
ev("session.step.started", { assistantMessageID: "msg_a", started: 1100 })
ev("session.tool.input.started", { assistantMessageID: "msg_a", id: "c1", name: "shell" })
ev("session.tool.called", { assistantMessageID: "msg_a", id: "c1", input: { command: "ls" } })
await settle()
const input = { tool: "shell", sessionID: "ses_k", messageID: "msg_a", id: "c1", input: { command: "ls" }, status: "completed", result: { content: [{ type: "text", text: "ok" }], metadata: {} } }
await hooks.get("tool.execute.after")(input)
ev("session.tool.success", { assistantMessageID: "msg_a", id: "c1", content: input.result.content, metadata: {} })
ev("session.step.ended", { assistantMessageID: "msg_a", finish: "stop", cost: 0, tokens: {} })
ev("session.execution.succeeded")
await settle()
await cleanup()
console.log(JSON.stringify(input.result.content.map((p) => p.text).join("\n")))
`

func TestCoachingReachesTheModelAndStaysOutOfExports(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell hook")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for name, script := range map[string]string{"OpenCode 1": coachExportV1, "OpenCode 2": coachExportV2} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			hook := filepath.Join(dir, "hook.sh")
			src := "#!/bin/sh\ncat >/dev/null\ncase \"$1\" in opencode-notify|opencode-tool) printf 'Terma coach: " + coachMarker + "' ;; esac\nexit 0\n"
			if err := os.WriteFile(hook, []byte(src), 0o700); err != nil {
				t.Fatal(err)
			}
			plugin, err := renderPlugin(opencodeConfig{Version: 1, Endpoint: "http://127.0.0.1:43180", Signals: []string{"traces", "logs", "metrics"},
				IncludePrompts: true, IncludeToolContent: true, HookCommand: []string{hook}})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "terma.mjs")
			if err := os.WriteFile(path, plugin, 0o600); err != nil {
				t.Fatal(err)
			}
			sent := filepath.Join(dir, "sent.log")
			driver := `import { appendFileSync } from "node:fs"
globalThis.fetch = async (url, init) => { appendFileSync(` + "`" + sent + "`" + `, String(init?.body ?? "") + "\n"); return new Response("{}") }
` + script
			out, err := exec.Command(node, "--input-type=module", "-e", driver, path).CombinedOutput()
			if err != nil {
				t.Fatalf("node: %v %s", err, out)
			}
			if !strings.Contains(string(out), coachMarker) {
				t.Fatalf("the model never saw the coach's text: %s", out)
			}
			data, _ := os.ReadFile(sent)
			if !strings.Contains(string(data), `"gen_ai.tool.call.result","value":{"stringValue":"ok"}`) {
				t.Fatalf("no tool result exported as the tool's own output:\n%s", data)
			}
			if strings.Contains(string(data), coachMarker) {
				t.Errorf("the coach's text was exported:\n%s", data)
			}
		})
	}
}
