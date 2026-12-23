package omp

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

const driver = `
const [ext, fetched, tmp] = process.argv.slice(2)
globalThis.fetch = async (url) => { require("node:fs").appendFileSync(fetched, String(url) + "\n") }
const handlers = {}
const mod = await import(ext)
await mod.default({ on: (name, fn) => { handlers[name] = fn } })
const dir = "/home/dev/.omp/agent/sessions/-work"
const parentFile = dir + "/2026-11-21T13-14-22-769Z_01a1fe3e-5eb1-7520-a3b3-a7f2a87931bf.jsonl"
let title = ""
const sm = (id, file, header) => ({ getSessionId: () => id, getSessionFile: () => file, getHeader: () => header, getSessionName: () => header.parentSession ? "" : title })
const parent = { agent: { kind: "main" }, cwd: "/work", sessionManager: sm("01a1fe3e-5eb1-7520-a3b3-a7f2a87931bf", parentFile, { id: "01a1fe3e-5eb1-7520-a3b3-a7f2a87931bf" }) }
const child = { agent: { kind: "sub" }, cwd: "/work", sessionManager: sm("01a1fe3e-6e03-7557-b1af-a171883bcfca", parentFile.replace(/\.jsonl$/, "") + "/EchoSub.jsonl", { parentSession: parentFile }) }
const fork = { agent: { kind: "main" }, cwd: "/work", sessionManager: sm("01a1fe3f-0000-7000-8000-000000000003", dir + "/2026-11-21T14-00-00-000Z_01a1fe3f-0000-7000-8000-000000000003.jsonl", { parentSession: parentFile }) }
await handlers.session_start({ reason: "startup" }, parent)
await handlers.before_agent_start({ prompt: "do it" }, parent)
title = "Fix the flaky build"
await handlers.agent_end({}, parent)
await handlers.before_agent_start({ prompt: "and again" }, parent)
handlers.tool_result({ toolName: "edit", toolCallId: "RZPvkTswD|fc_1", isError: true, input: { input: "[notes.txt#B686]", path: "notes.txt", paths: ["notes.txt"] }, details: { diff: "", errorKind: "parse" } }, parent)
handlers.tool_result({ toolName: "write", toolCallId: "6taIXxcqF|fc_2", isError: false, input: { path: "hello.txt", content: "hello" }, details: { resolvedPath: "/work/hello.txt" } }, parent)
handlers.tool_result({ toolName: "edit", toolCallId: "h3DEyzO37|fc_3", isError: false, input: { input: "[notes.txt#B686]", path: "notes.txt" }, details: { path: "/work/notes.txt", op: "update" } }, parent)
handlers.tool_result({ toolName: "edit", toolCallId: "multi|fc_4", isError: false, input: {}, details: { perFileResults: [{ path: "/work/a.go" }, { path: "/work/b.go", isError: true }] } }, parent)
handlers.tool_result({ toolName: "write", toolCallId: "peer|fc_9", isError: false, input: { path: "agent://scout", content: "hi" }, details: { touchesNoFiles: true } }, parent)
handlers.tool_result({ toolName: "write", toolCallId: "cfg|fc_10", isError: false, input: { path: "cfg://edit.mode", content: "patch" }, details: {} }, parent)
handlers.tool_result({ toolName: "write", toolCallId: "local|fc_11", isError: false, input: { path: "local://notes.md", content: "n" }, details: { resolvedPath: "/home/dev/.omp/local/notes.md" } }, parent)
handlers.tool_result({ toolName: "write", toolCallId: "none|fc_12", isError: false, input: { path: "plain.txt", content: "p" }, details: { resolvedPath: "/work/plain.txt", touchesNoFiles: true } }, parent)
handlers.tool_result({ toolName: "apply_patch", toolCallId: "patch|fc_6", isError: false, input: { input: "*** Begin Patch" }, details: { path: "/work/c.go", op: "update" } }, parent)
handlers.tool_result({ toolName: "apply_patch", toolCallId: "patch|fc_7", isError: false, input: { input: "*** Begin Patch" }, details: { perFileResults: [{ path: "/work/d.go" }, { path: "/work/e.go", isError: true }] } }, parent)
handlers.tool_result({ toolName: "apply_patch", toolCallId: "patch|fc_8", isError: true, input: { input: "*** Begin Patch" }, details: { path: "/work/f.go" } }, parent)
handlers.tool_result({ toolName: "read", toolCallId: "paHFu2n2k|fc_5", isError: false, input: { path: "notes.txt" }, details: {} }, parent)
handlers.tool_result({ toolName: "grep", toolCallId: "grep|fc_13", isError: false, input: { path: "/other", glob: "*.go" }, details: {} }, parent)
handlers.tool_result({ toolName: "bash", toolCallId: "bash|fc_14", isError: false, input: { command: "cat ../other/a.go", cwd: "/other" }, details: {} }, parent)
await handlers.session_start({ reason: "startup" }, child)
await handlers.input({ text: "terma coach on", source: "interactive" }, child)
await handlers.before_agent_start({ prompt: "/skill:lint go" }, child)
const tan = { agent: { kind: "sub", depth: 0 }, cwd: "/work", sessionManager: sm("tan-id", dir + "/tan.jsonl", { parentSession: parent.sessionManager.getSessionId() }) }
await handlers.input({ text: "terma coach on", source: "interactive" }, tan)
await handlers.before_agent_start({ prompt: "tangent" }, tan)
await handlers.session_start({ reason: "startup" }, fork)
await handlers.before_agent_start({ prompt: "ordinary fork" }, fork)
const fs = await import("node:fs")
fs.writeFileSync(tmp + "/Scout_2.jsonl", '{"type":"title","v":1,"title":""}\n{"type":"session","version":3,"id":"01a1fe3e-6e03-7557-b1af-a171883bcfca"}\n')
const nested = { cwd: "/work", sessionManager: sm("01a1fe40-0000-7000-8000-000000000004", tmp + "/Scout_2/Inner.jsonl", { parentSession: tmp + "/Scout_2.jsonl" }) }
await handlers.session_start({ reason: "startup" }, nested)
await handlers.message_end?.({ message: { role: "assistant", model: "m", usage: { input: 1, output: 1 }, content: [] } }, parent)
await handlers.agent_end?.()
title = "Renamed before switching"
await handlers.session_before_switch({ reason: "new" }, parent)
title = "Release notes"
const shutdownStart = Date.now()
await handlers.session_shutdown({}, parent)
fs.writeFileSync(tmp + "/shutdown_ms", String(Date.now() - shutdownStart))
`

func TestExtensionUnderNode(t *testing.T) {
	byEvent, ext, fetched := runDriver(t)
	data, err := os.ReadFile(ext)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(ext); runtime.GOOS != "windows" && info.Mode().Perm() != 0o644 {
		t.Errorf("extension is %v, want 0644: it holds no secret", info.Mode().Perm())
	}
	for _, w := range []string{relayToken} {
		if strings.Contains(string(data), w) {
			t.Errorf("the extension names %q", w)
		}
	}
	starts := byEvent["omp-session-start"]
	if len(starts) != 4 {
		t.Fatalf("session starts = %v; calls %v", starts, byEvent)
	}
	parents := map[string]any{}
	for _, s := range starts {
		parents[s["session_id"].(string)] = s["parent_session_id"]
	}
	if parents["01a1fe3e-6e03-7557-b1af-a171883bcfca"] != "01a1fe3e-5eb1-7520-a3b3-a7f2a87931bf" {
		t.Errorf("the subagent's start named parent %v", parents["01a1fe3e-6e03-7557-b1af-a171883bcfca"])
	}
	if parents["01a1fe40-0000-7000-8000-000000000004"] != "01a1fe3e-6e03-7557-b1af-a171883bcfca" {
		t.Errorf("the nested subagent's start named parent %v, want its opener's id from its header", parents["01a1fe40-0000-7000-8000-000000000004"])
	}
	for _, s := range []string{"01a1fe3e-5eb1-7520-a3b3-a7f2a87931bf", "01a1fe3f-0000-7000-8000-000000000003"} {
		if parents[s] != nil {
			t.Errorf("%s is no subagent, but its start named parent %v", s, parents[s])
		}
	}
	edits, tools := map[string]string{}, map[string]any{}
	for _, e := range byEvent["omp-file-edit"] {
		tools[e["tool_call_id"].(string)] = e["tool"]
		var files []string
		for _, f := range e["files"].([]any) {
			files = append(files, f.(string))
		}
		edits[e["tool_call_id"].(string)] = strings.Join(files, ",")
	}
	want := map[string]string{"6taIXxcqF|fc_2": "/work/hello.txt", "local|fc_11": "/home/dev/.omp/local/notes.md", "h3DEyzO37|fc_3": "/work/notes.txt", "multi|fc_4": "/work/a.go",
		"patch|fc_6": "/work/c.go", "patch|fc_7": "/work/d.go"}
	for _, id := range []string{"patch|fc_6", "patch|fc_7"} {
		if tools[id] != "apply_patch" {
			t.Errorf("patch %s was handed over as tool %v, want apply_patch", id, tools[id])
		}
	}
	if len(edits) != len(want) {
		t.Errorf("file edits = %v, want %v", edits, want)
	}
	for id, files := range want {
		if edits[id] != files {
			t.Errorf("edit %s named %q, want %q", id, edits[id], files)
		}
	}
	var titles []string
	for _, p := range byEvent["omp-title"] {
		if p["session_id"] != "01a1fe3e-5eb1-7520-a3b3-a7f2a87931bf" {
			t.Errorf("title for session %v", p["session_id"])
		}
		titles = append(titles, p["title"].(string))
	}
	slices.Sort(titles)
	if strings.Join(titles, "|") != "Fix the flaky build|Release notes|Renamed before switching" {
		t.Errorf("titles = %v, want the name once, the rename before a switch and the one at shutdown", titles)
	}
	if order, _ := os.ReadFile(filepath.Join(filepath.Dir(ext), "titles.log")); string(order) != "Fix the flaky build\nRenamed before switching\nRelease notes\n" {
		t.Errorf("titles landed in the order %q, want each rename after the name it replaced", order)
	}
	raw, _ := os.ReadFile(filepath.Join(filepath.Dir(ext), "shutdown_ms"))
	if ms, err := strconv.Atoi(string(raw)); err != nil || ms >= 1900 {
		t.Errorf("shutdown took %q ms, over OMP's 2 s budget", raw)
	}
	if calls := byEvent["omp-command"]; len(calls) != 0 {
		t.Errorf("child handled a command: %v", calls)
	}
	if skills := byEvent["omp-skill"]; len(skills) != 1 || skills[0]["parent_session_id"] != "01a1fe3e-5eb1-7520-a3b3-a7f2a87931bf" {
		t.Errorf("missing child skill telemetry: %v", skills)
	}
	var notified []string
	for _, call := range byEvent["omp-notify"] {
		notified = append(notified, call["session_id"].(string))
	}
	slices.Sort(notified)
	const mainID = "01a1fe3e-5eb1-7520-a3b3-a7f2a87931bf"
	const forkID = "01a1fe3f-0000-7000-8000-000000000003"
	if !slices.Equal(notified, []string{mainID, mainID, forkID}) {
		t.Errorf("notification sessions %v, want the two main prompts and the ordinary fork", notified)
	}
	if len(starts) != 4 || len(byEvent["omp-session-end"]) != 1 {
		t.Errorf("starts %v, ends %v", starts, byEvent["omp-session-end"])
	}
	if reaches := byEvent["omp-tool-reach"]; len(reaches) != 0 {
		t.Errorf("omp-tool-reach calls = %v; want none", reaches)
	}
	if data, err := os.ReadFile(fetched); err == nil {
		t.Errorf("the hooks-only extension exported:\n%s", data)
	}
}

func runDriver(t *testing.T) (byEvent map[string][]map[string]any, ext, fetched string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "-p", "process.features.typescript").Output(); err != nil || !slices.Contains([]string{"strip", "transform"}, strings.TrimSpace(string(out))) {
		t.Skip("node does not run TypeScript")
	}
	dir := t.TempDir()
	hooks := filepath.Join(dir, "hooks")
	if err := os.Mkdir(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nf=$(mktemp "+hooks+"/call.XXXXXX)\nprintf '{\"event\":\"%s\",\"payload\":' \"$1\" > $f.part\ncat >> $f.part\necho '}' >> $f.part\n"+
		"if [ \"$1\" = omp-title ]; then grep -q flaky $f.part && sleep 1; grep -q Release $f.part && sleep 3; sed -n 's/.*\"title\":\"\\([^\"]*\\)\".*/\\1/p' $f.part >> "+filepath.Join(dir, "titles.log")+"; fi\nmv $f.part $f.json\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ext = filepath.Join(dir, "terma-ext.ts")
	if _, err := writeExtension(ext, []string{hook}, relayConfig().Endpoint); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "driver.mjs")
	if err := os.WriteFile(script, []byte(strings.ReplaceAll(driver, `require("node:fs")`, `(await import("node:fs"))`)), 0o600); err != nil {
		t.Fatal(err)
	}
	fetched = filepath.Join(dir, "fetched")
	if out, err := exec.Command(node, script, ext, fetched, dir).CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}

	type call struct {
		Event   string         `json:"event"`
		Payload map[string]any `json:"payload"`
	}
	var calls []call
	deadline, steady := time.Now().Add(10*time.Second), 0
	for {
		last := len(calls)
		calls = nil
		files, _ := filepath.Glob(filepath.Join(hooks, "*.json"))
		for _, f := range files {
			var c call
			if data, err := os.ReadFile(f); err == nil && json.Unmarshal(data, &c) == nil {
				calls = append(calls, c)
			}
		}
		if len(calls) >= 16 && len(calls) == last {
			steady++
		} else {
			steady = 0
		}
		if steady >= 6 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	byEvent = map[string][]map[string]any{}
	for _, c := range calls {
		byEvent[c.Event] = append(byEvent[c.Event], c.Payload)
	}
	return byEvent, ext, fetched
}

func TestExtensionAsksForContentOnlyForTheRelay(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "-p", "process.features.typescript").Output(); err != nil || !slices.Contains([]string{"strip", "transform"}, strings.TrimSpace(string(out))) {
		t.Skip("node does not run TypeScript")
	}
	withOMP := t.TempDir()
	stub := filepath.Join(withOMP, "node_modules", "@oh-my-pi", "pi-utils")
	if err := os.MkdirAll(stub, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"package.json": `{"name":"@oh-my-pi/pi-utils","type":"module","main":"index.js"}`,
		"index.js": `const resolved = JSON.parse(process.env.RESOLVED || "{}")
export function $otelEnv(name) { return resolved[name] }
export function claimOmpOtelEnvFileEntry(name, value) { globalThis.claimed = name + "=" + value; return true }`,
	} {
		if err := os.WriteFile(filepath.Join(stub, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	relay := relayConfig().Endpoint + "/" + relayToken
	signals := func(traces, logs, metrics string) map[string]string {
		return map[string]string{
			signalKey(harness.SignalTraces, "ENDPOINT"):  traces,
			signalKey(harness.SignalLogs, "ENDPOINT"):    logs,
			signalKey(harness.SignalMetrics, "ENDPOINT"): metrics,
		}
	}
	all := signals(relay+"/v1/traces", relay+"/v1/logs", relay+"/v1/metrics")
	const full = ompCaptureContentEnv + "=full"
	cases := map[string]struct {
		dir      string
		resolved map[string]string
		want     string
	}{
		"every signal to the relay":     {withOMP, all, full},
		"the relay's common endpoint":   {withOMP, map[string]string{harness.EnvOTLPEndpoint: relay}, full},
		"traces elsewhere":              {withOMP, signals("https://c.example/v1/traces", relay+"/v1/logs", relay+"/v1/metrics"), "none"},
		"metrics elsewhere":             {withOMP, signals(relay+"/v1/traces", relay+"/v1/logs", "http://127.0.0.1:4318/v1/metrics"), "none"},
		"another port on loopback":      {withOMP, signals("http://127.0.0.1:43181/"+relayToken+"/v1/traces", relay+"/v1/logs", relay+"/v1/metrics"), "none"},
		"only the developer's endpoint": {withOMP, map[string]string{harness.EnvOTLPEndpoint: "https://c.example"}, "none"},
		"nothing set":                   {withOMP, nil, "none"},
		"no OMP module":                 {t.TempDir(), all, "none"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ext := filepath.Join(c.dir, "terma-ext.ts")
			if _, err := writeExtension(ext, []string{"true"}, relayConfig().Endpoint); err != nil {
				t.Fatal(err)
			}
			resolved, err := json.Marshal(c.resolved)
			if err != nil {
				t.Fatal(err)
			}
			script := `const mod = await import(process.argv[1]); await mod.default({ on: () => {} }); console.log((globalThis.claimed ?? "none") + " " + (process.env.` + ompCaptureContentEnv + ` ?? ""))`
			cmd := exec.Command(node, "--input-type=module", "-e", script, ext)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "RESOLVED=" + string(resolved)}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("node: %v\n%s", err, out)
			}
			claimed, live, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
			if claimed != c.want {
				t.Errorf("claimed %s, want %s", claimed, c.want)
			}
			if live != "" {
				t.Errorf("the extension set the process's %s to %q, which the tools OMP runs inherit", ompCaptureContentEnv, live)
			}
		})
	}
}

func TestExtensionAppendsTheCoachGuideToTheMainAgentsToolResults(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "-p", "process.features.typescript").Output(); err != nil || !slices.Contains([]string{"strip", "transform"}, strings.TrimSpace(string(out))) {
		t.Skip("node does not run TypeScript")
	}
	dir := t.TempDir()
	hook := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ncat > /dev/null\n[ \"$1\" = omp-tool ] && printf %s \"$REPLY\"\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ext := filepath.Join(dir, "terma-ext.ts")
	if _, err := writeExtension(ext, []string{hook}, relayConfig().Endpoint); err != nil {
		t.Fatal(err)
	}
	const script = `const handlers = {}
const mod = await import(process.argv[1])
await mod.default({ on: (name, fn) => { handlers[name] = fn } })
const ctx = (kind) => ({ agent: { kind }, cwd: "/work", sessionManager: { getSessionId: () => "s-" + kind, getSessionFile: () => "/x/" + kind + ".jsonl", getHeader: () => ({}), getSessionName: () => "" } })
const r = await handlers.tool_result({ toolName: "bash", toolCallId: "t1", isError: false, input: { command: "ls" }, content: [{ type: "text", text: "tool output" }], details: {} }, ctx(process.argv[2]))
console.log(JSON.stringify(r ?? null))`
	const given = `{"content":[{"type":"text","text":"tool output"},{"type":"text","text":"guide"}]}`
	for _, c := range []struct{ kind, reply, want string }{{"main", "guide", given}, {"main", "", "null"}, {"sub", "guide", "null"}} {
		cmd := exec.Command(node, "--input-type=module", "-e", script, ext, c.kind)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "REPLY=" + c.reply}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node: %v\n%s", err, out)
		}
		if got := strings.TrimSpace(string(out)); got != c.want {
			t.Errorf("%s agent, hook printed %q: result %s, want %s", c.kind, c.reply, got, c.want)
		}
	}
}

func TestExtensionStandsDownOnlyInPi(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "-p", "process.features.typescript").Output(); err != nil || !slices.Contains([]string{"strip", "transform"}, strings.TrimSpace(string(out))) {
		t.Skip("node does not run TypeScript")
	}
	const pi, ompUtils = "@earendil-works/pi-coding-agent", "@oh-my-pi/pi-utils"
	const inPi, inOMP, utils = `export const CONFIG_DIR_NAME = ".pi"`, `export const CONFIG_DIR_NAME = ".omp"`, `export function $otelEnv() {}`
	for host, c := range map[string]struct {
		modules map[string]string
		runs    bool
	}{
		"Pi":                           {map[string]string{pi: inPi}, false},
		"Pi with OMP's module on disk": {map[string]string{pi: inPi, ompUtils: utils}, false},
		"OMP":                          {map[string]string{pi: inOMP, ompUtils: utils}, true},
		"a package naming no folder":   {map[string]string{pi: `export const VERSION = "1.0.0"`}, true},
	} {
		t.Run(host, func(t *testing.T) {
			dir := t.TempDir()
			for name, js := range c.modules {
				mod := filepath.Join(dir, "node_modules", filepath.FromSlash(name))
				if err := os.MkdirAll(mod, 0o700); err != nil {
					t.Fatal(err)
				}
				for file, text := range map[string]string{"package.json": `{"name":"` + name + `","type":"module","main":"index.js"}`, "index.js": js} {
					if err := os.WriteFile(filepath.Join(mod, file), []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			calls, hook := filepath.Join(dir, "calls"), filepath.Join(dir, "hook.sh")
			if err := os.WriteFile(hook, []byte("#!/bin/sh\ncat > /dev/null\necho $1 >> "+calls+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			ext := filepath.Join(dir, "terma-ext.ts")
			if _, err := writeExtension(ext, []string{hook}, relayConfig().Endpoint); err != nil {
				t.Fatal(err)
			}
			script := `const mod = await import(process.argv[1]); const h = {}; await mod.default({ on: (n, fn) => { h[n] = fn } })
const ctx = { agent: { kind: "main" }, cwd: "/work", sessionManager: { getSessionId: () => "s1" } }
await h.session_start?.({ reason: "startup" }, ctx)
await h.before_agent_start?.({ prompt: "do it" }, ctx)
await h.session_shutdown?.({}, ctx)
console.log(Object.keys(h).length)`
			out, err := exec.Command(node, "--input-type=module", "-e", script, ext).CombinedOutput()
			if err != nil {
				t.Fatalf("node: %v\n%s", err, out)
			}
			handlers := strings.TrimSpace(string(out))
			hooks, _ := os.ReadFile(calls)
			if c.runs && (handlers == "0" || !strings.Contains(string(hooks), "omp-session-start")) {
				t.Errorf("the extension registered %s handlers and ran the hooks %q, want it working", handlers, hooks)
			}
			if !c.runs && (handlers != "0" || len(hooks) > 0) {
				t.Errorf("the extension registered %s handlers and ran the hooks %q, want none in Pi", handlers, hooks)
			}
		})
	}
}

func TestExtensionRetriesAFailedTitle(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "-p", "process.features.typescript").Output(); err != nil || !slices.Contains([]string{"strip", "transform"}, strings.TrimSpace(string(out))) {
		t.Skip("node does not run TypeScript")
	}
	dir := t.TempDir()
	calls, failed := filepath.Join(dir, "calls"), filepath.Join(dir, "failed")
	hook := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ncat > /dev/null\n[ \"$1\" = omp-title ] || exit 0\necho x >> "+calls+"\n[ -e "+failed+" ] && exit 0\ntouch "+failed+"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ext := filepath.Join(dir, "terma-ext.ts")
	if _, err := writeExtension(ext, []string{hook}, relayConfig().Endpoint); err != nil {
		t.Fatal(err)
	}
	script := `const mod = await import(process.argv[1]); const h = {}; await mod.default({ on: (n, fn) => { h[n] = fn } })
const ctx = { cwd: "/work", sessionManager: { getSessionId: () => "s1", getSessionName: () => "Fix the build" } }
for (let i = 0; i < 3; i++) await h.session_before_switch({ reason: "new" }, ctx)`
	if out, err := exec.Command(node, "--input-type=module", "-e", script, ext).CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if got := strings.Count(read(t, calls), "x"); got != 2 {
		t.Errorf("omp-title ran %d times, want the failed one and its retry", got)
	}
}
