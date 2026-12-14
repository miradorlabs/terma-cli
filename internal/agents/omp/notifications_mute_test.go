package omp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOmpCommandAnswersOnlyTheMutePhrase(t *testing.T) {
	env, _, out := ompPromptEnv(t, true)
	run := Agent{}.Events()["omp-command"]
	for _, c := range [][2]string{
		{`{"text":"terma status"}`, "Terma notifications are on (experimental). To pause them, type `terma snooze` (until tomorrow), or `terma off` to turn them off."},
		{`{"text":"terma off"}`, "Terma notifications are off. If you ever want them back, type `terma on`."},
		{`{"text":"terma off please"}`, ""},
		{`{"text":"hello"}`, ""},
	} {
		text, want := c[0], c[1]
		out.Reset()
		env.Stdin = strings.NewReader(text)
		if err := run(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); want == "" && got != "" || want != "" && !strings.HasPrefix(got, want) {
			t.Errorf("%s printed %q, want %q", text, got, want)
		}
	}
}

func TestExtensionHandlesTheMutePhraseWithoutATurn(t *testing.T) {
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
	script := "#!/bin/sh\necho \"$1 $(cat)\" >> " + calls + "\n[ \"$1\" = omp-command ] || exit 0\nprintf 'Terma notifications are off.\\n'\n"
	if err := os.WriteFile(hook, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ext := filepath.Join(dir, "terma-ext.ts")
	if _, err := writeExtension(ext, []string{hook}, relayConfig().Endpoint); err != nil {
		t.Fatal(err)
	}
	drive := `const mod = await import(process.argv[1]); const h = {}; await mod.default({ on: (n, fn) => { h[n] = fn } })
const notes = []
const ctx = { agent: { kind: "main" }, cwd: "/work", sessionManager: { getSessionId: () => "s1" }, ui: { notify: (m, l) => notes.push(l + ":" + m) } }
for (const source of ["extension", "rpc", undefined]) {
  if (await h.input({ text: "terma on", source }, ctx)) throw Error("handled non-interactive input")
}
const a = await h.input({ text: " terma off ", source: "interactive" }, ctx)
const b = await h.input({ text: "hello", source: "interactive" }, ctx)
const c = await h.input({ text: "\"Terma off.\"", source: "interactive" }, ctx)
const d = await h.input({ text: "terminal off", source: "interactive" }, ctx)
ctx.ui.notify = () => { throw Error("UI closed") }
if (!(await h.input({ text: "terma on", source: "interactive" }, ctx))?.handled) throw Error("forwarded a handled command")
console.log(JSON.stringify([a, b === undefined ? "undefined" : b, c, d === undefined ? "undefined" : d, notes]))`
	out, err := exec.Command(node, "--input-type=module", "-e", drive, ext).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if got, want := strings.TrimSpace(string(out)), `[{"handled":true},"undefined",{"handled":true},"undefined",["info:Terma notifications are off.","info:Terma notifications are off."]]`; got != want {
		t.Errorf("input returned %s, want %s", got, want)
	}
	if got := read(t, calls); got != "omp-command {\"text\":\" terma off \"}\nomp-command {\"text\":\"\\\"Terma off.\\\"\"}\nomp-command {\"text\":\"terma on\"}\n" {
		t.Errorf("hook calls = %q, want one omp-command for the phrase only", got)
	}
}
