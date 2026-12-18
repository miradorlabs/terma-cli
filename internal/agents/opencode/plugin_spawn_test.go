package opencode

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

const stubOutEnv = "TERMA_STUB_OUT"

func TestMain(m *testing.M) {
	if dir := os.Getenv(stubOutEnv); dir != "" {
		os.Exit(stubTerma(dir))
	}
	os.Exit(m.Run())
}

func stubTerma(dir string) int {
	in, err := io.ReadAll(os.Stdin)
	if err != nil || len(os.Args) < 2 {
		return 1
	}
	event := os.Args[len(os.Args)-1]
	record := strings.Join(os.Args[1:], " ") + "\n" + string(in)
	if os.WriteFile(filepath.Join(dir, event), []byte(record), 0o600) != nil {
		return 1
	}
	return 0
}

var childCall = regexp.MustCompile(`\b(spawn|execFile)\(`)

func TestPluginHidesEveryChildWindow(t *testing.T) {
	var calls int
	for i, line := range strings.Split(opencodePluginSource, "\n") {
		if !childCall.MatchString(line) {
			continue
		}
		calls++
		if !strings.Contains(line, "windowsHide: true") {
			t.Errorf("terma.js:%d starts a child without windowsHide: true, so on Windows a console window flashes on every hook when OpenCode has none: %s", i+1, strings.TrimSpace(line))
		}
	}
	if calls < 3 {
		t.Fatalf("found %d spawn/execFile calls in the plugin, want at least 3: point this test at how the plugin starts terma", calls)
	}
}

func TestPluginRunsCopiedTermaWithArgvAndStdin(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "Jo O'Neil (dev) é")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	terma := filepath.Join(dir, "terma")
	if runtime.GOOS == "windows" {
		terma += ".exe"
	}
	if err := os.WriteFile(terma, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(terma, "-test.run=^$").CombinedOutput(); err != nil {
		t.Fatalf("warming the copied terma: %v\n%s", err, output)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	src, err := renderPlugin(opencodeConfig{
		Version:     1,
		Endpoint:    srv.URL,
		Signals:     []string{"traces"},
		HookCommand: []string{terma, "hook"},
	})
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	pluginPath := filepath.Join(work, "terma.mjs")
	if err := os.WriteFile(pluginPath, src, 0o600); err != nil {
		t.Fatal(err)
	}
	driver := `
import { pathToFileURL } from "node:url"
const [, , plugin, repo] = process.argv
const mod = await import(pathToFileURL(plugin).href)
const hooks = await mod.default.server({ directory: repo, worktree: repo })
const info = { id: "ses_win", directory: repo, version: "1.19.6", title: "New session - 2026-01-01T00:00:00.000Z", time: { created: Date.now() - 1000 } }
await hooks.event({ event: { type: "session.created", properties: { info } } })
await hooks["chat.message"]({ sessionID: "ses_win" }, { message: { id: "msg_1" }, parts: [{ type: "text", text: "hi" }] })
await hooks.dispose()
`
	script := filepath.Join(work, "driver.mjs")
	if err := os.WriteFile(script, []byte(driver), 0o600); err != nil {
		t.Fatal(err)
	}
	out, repo := t.TempDir(), t.TempDir()
	t.Setenv(stubOutEnv, out)
	if output, err := exec.Command(node, script, pluginPath, repo).CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, output)
	}
	for _, event := range []string{"opencode-session-start", "opencode-prompt"} {
		got, err := os.ReadFile(filepath.Join(out, event))
		if err != nil {
			t.Fatalf("terma was not run for %s: %v", event, err)
		}
		args, stdin, _ := strings.Cut(string(got), "\n")
		if args != "hook "+event {
			t.Errorf("%s: terma got args %q, want %q", event, args, "hook "+event)
		}
		var payload struct {
			SessionID string `json:"session_id"`
			Cwd       string `json:"cwd"`
		}
		if err := json.Unmarshal([]byte(stdin), &payload); err != nil || payload.SessionID != "ses_win" || payload.Cwd != repo {
			t.Errorf("%s: terma got stdin %q (%v), want session ses_win in %s", event, stdin, err, repo)
		}
	}
}
