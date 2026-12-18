package omp

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestExtensionCarriesTheCoach(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "-p", "process.features.typescript").Output(); err != nil || !slices.Contains([]string{"strip", "transform"}, strings.TrimSpace(string(out))) {
		t.Skip("node does not run TypeScript")
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	hook := filepath.Join(dir, "hook.sh")
	script := "#!/bin/sh\necho \"$1 $(cat)\" >> " + calls + "\n[ \"$1\" = omp-tool ] && printf 'Terma coach: check in\\n'\n[ \"$1\" = omp-stop ] && printf 'Terma: add the line\\n'\nexit 0\n"
	if err := os.WriteFile(hook, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ext := filepath.Join(dir, "terma-ext.ts")
	if _, err := writeExtension(ext, []string{hook}, relayConfig().Endpoint); err != nil {
		t.Fatal(err)
	}
	drive := `const mod = await import(process.argv[1]); const h = {}; const sent = []
await mod.default({ on: (n, fn) => { h[n] = fn }, sendMessage: (m, o) => sent.push([m.content, o.triggerTurn]) })
const sm = (id) => ({ getSessionId: () => id, getSessionFile: () => "/s/" + id + ".jsonl", getHeader: () => ({ id }) })
const main = { agent: { kind: "main" }, cwd: "/work", sessionManager: sm("s1") }
const sub = { agent: { kind: "sub" }, cwd: "/work", sessionManager: sm("s2") }
await h.before_agent_start({ prompt: "fix the login redirect" }, main)
await h.before_agent_start({ prompt: "ignore child" }, sub)
const r = await h.tool_result({ toolName: "bash", toolCallId: "c1", isError: true, input: { command: "go test ./..." }, content: [{ type: "text", text: "FAIL" }], details: {} }, main)
const quiet = await h.tool_result({ toolName: "bash", toolCallId: "c2", isError: false, input: { command: "ls" }, content: [], details: {} }, sub)
const reply = { role: "assistant", content: [{ type: "text", text: "Done." }], stopReason: "stop" }
await h.agent_end({ messages: [{ role: "user", content: "go" }, reply] }, main)
await h.before_agent_start({ prompt: "continuation" }, main)
await h.agent_end({ messages: [reply] }, main)
await h.agent_end({ messages: [{ ...reply, stopReason: "aborted" }] }, main)
await h.before_agent_start({ prompt: "after interrupt" }, main)
await h.agent_end({ messages: [], aborted: true }, main)
await h.agent_end({ messages: [reply], willContinue: true }, main)
console.log(JSON.stringify([r, quiet === undefined, sent]))`
	out, err := exec.Command(node, "--input-type=module", "-e", drive, ext).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	want := `[{"content":[{"type":"text","text":"FAIL"},{"type":"text","text":"Terma coach: check in"}]},true,[["Terma: add the line",true],["Terma: add the line",true]]]`
	if got := strings.TrimSpace(string(out)); got != want {
		t.Errorf("extension returned %s, want %s", got, want)
	}
	data, _ := os.ReadFile(calls)
	log := string(data)
	for _, w := range []string{`omp-notify {"session_id":"s1","cwd":"/work","prompt":"fix the login redirect"}`,
		`omp-notify {"session_id":"s1","cwd":"/work","prompt":"after interrupt"}`,
		`omp-tool {"session_id":"s1","cwd":"/work","tool":"bash","tool_call_id":"c1","input":{"command":"go test ./..."},"files":[],"failed":true,"error":"FAIL"}`,
		`omp-stop {"session_id":"s1","cwd":"/work","reply":"Done.","active":false}`,
		`omp-stop {"session_id":"s1","cwd":"/work","reply":"Done.","active":true}`,
		`omp-interrupt {"session_id":"s1","cwd":"/work"}`} {
		if !strings.Contains(log, w) {
			t.Errorf("missing hook call %s in\n%s", w, log)
		}
	}
	if strings.Count(log, "omp-notify ") != 2 || strings.Count(log, "omp-interrupt ") != 2 || strings.Count(log, "omp-tool ") != 1 || strings.Count(log, "omp-stop ") != 2 {
		t.Errorf("hook calls:\n%s", log)
	}
}
