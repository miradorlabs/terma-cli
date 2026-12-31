package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func startDesktopServer(t *testing.T, home string, env ...string) bool {
	t.Helper()
	bin := filepath.Join(home, "Applications", "ChatGPT.app", desktopServerPath)
	if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Minute) }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("build a stand-in for the desktop app's server: %v %s", err, out)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for range 50 {
		if _, ok := runningDesktopServer(); ok {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestDesktopAppStartedBeforeATokenChangeIsFlagged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	a := Agent{ConfigDir: t.TempDir()}
	cfg := agents.RelayConfig{Endpoint: "http://127.0.0.1:43180", Token: "tok"}
	if _, err := a.ConfigureRelay(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if !startDesktopServer(t, home) {
		t.Fatal("the stand-in desktop server was not found running")
	}
	time.Sleep(1100 * time.Millisecond)

	reopens := func(res agents.RelayResult) bool {
		return strings.Contains(strings.Join(res.Notes, "\n"), "Quit and reopen the Codex desktop app")
	}

	res, err := a.ConfigureRelay(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if reopens(res) {
		t.Fatalf("an unchanged config asked to reopen the desktop app: %v", res.Notes)
	}
	if _, _, stale := a.RelayProblem(""); stale {
		t.Fatal("doctor flagged a desktop app started after the config")
	}

	cfg.Token = "tok2"
	res, err = a.ConfigureRelay(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !reopens(res) {
		t.Fatalf("a new relay token for the same endpoint did not ask to reopen the running desktop app: %v", res.Notes)
	}
	detail, fix, stale := a.RelayProblem("")
	if !stale || !strings.Contains(detail, "desktop app") || fix != desktopReopen {
		t.Fatalf("doctor did not flag the desktop app still holding the old token: %q %q %v", detail, fix, stale)
	}
}

func TestDesktopAppServingAnotherCodexHomeIsIgnored(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	if startDesktopServer(t, home, "CODEX_HOME="+t.TempDir()) {
		t.Fatal("a desktop server serving another Codex home was taken for this one")
	}
}
