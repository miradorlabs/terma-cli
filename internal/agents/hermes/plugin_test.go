package hermes

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderHermesPluginIsValidPython(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	cfg := pluginConfig{Endpoint: "http://127.0.0.1:43180", Headers: map[string]string{"Authorization": `Bearer t0k"en\é`},
		IncludePrompts: true, HookCommand: []string{"/Users/x y/.local/bin/terma", "hook"}}
	text, err := renderPlugin(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.py"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(python, "-c", "import sys; sys.path.insert(0, sys.argv[1]); import p, json; print(json.dumps(p.CONFIG, sort_keys=True))", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v\n%s", err, out)
	}
	for _, want := range []string{`"Bearer t0k\"en\\\u00e9"`, `"/Users/x y/.local/bin/terma"`, `"includePrompts": true`, `"includeToolContent": false`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("CONFIG lacks %s:\n%s", want, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "raw.py"), []byte(hermesPluginTemplate), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(python, "-c", "import sys; sys.path.insert(0, sys.argv[1]); import raw; assert raw.CONFIG is None", dir).CombinedOutput(); err != nil {
		t.Fatalf("the raw template is not inert: %v\n%s", err, out)
	}
}

func TestOnlyAnEditHermesMadeIsReported(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	text, err := renderPlugin(pluginConfig{Endpoint: "http://127.0.0.1:1", HookCommand: []string{"terma", "hook"}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.py"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	const script = `
import json, sys
sys.path.insert(0, sys.argv[1])
import p
sent = []
p._cwd = lambda: "/repo"
p._terma_hook = lambda event, payload, wait=False: sent.append((event, payload["file"]))
refused = json.dumps({"error": "Refusing to write to sensitive system path"})
written = json.dumps({"bytes_written": 3, "files_modified": ["/repo/a"]})
cases = {
    "ok": ("ok", written),
    "ok, a linter complained": ("ok", json.dumps({"bytes_written": 3, "lint": {"status": "error"}, "error": None})),
    "no status": (None, written),
    "no status, plain text": ("", "patched"),
    "no status, result object": ("", {"bytes_written": 3}),
    "error": ("error", refused),
    "blocked": ("blocked", refused),
    "cancelled": ("cancelled", refused),
    "timeout": ("timeout", refused),
    "unknown status": ("deferred", written),
    "no status, error": ("", refused),
    "no status, error object": (None, {"error": "denied"}),
}
for name, (status, result) in cases.items():
    for tool in ("write_file", "patch"):
        sent.clear()
        kwargs = {} if status is None else {"status": status}
        p._on_post_tool_call(session_id="s", tool_name=tool, args={"path": "a"}, result=result, **kwargs)
        want = [("hermes-file-edit", "a")] if name.startswith("ok") or name in ("no status", "no status, plain text", "no status, result object") else []
        if sent != want:
            print(f"{tool}, {name}: sent {sent}, want {want}")
if len(p._spans) != 2 * len(cases):
    print(f"{len(p._spans)} spans for {2 * len(cases)} calls")
`
	if out, err := exec.Command(python, "-c", script, dir).CombinedOutput(); err != nil || len(out) != 0 {
		t.Errorf("%v\n%s", err, out)
	}
}
