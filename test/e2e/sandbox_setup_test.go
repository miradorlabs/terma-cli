package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func useFreshBuild(t *testing.T) {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "terma")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/terma")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}
	t.Setenv("TERMA_E2E", "1")
	t.Setenv("TERMA_E2E_BINARY", binary)
}

func TestSandboxSetupWithoutADefaultProjectFailsFast(t *testing.T) {
	useFreshBuild(t)
	sb := New(t, Isolated, WithoutDefaultProject())
	start := time.Now()
	out, err := sb.trySetup(nil, "--project", sb.ProjectID, "--harness", setupHarnesses)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("setup succeeded for an account with no default project:\n%s", out)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("setup took %s to fail for an account with no default project, want a few seconds:\n%s", elapsed, out)
	}
	for _, want := range []string{"no default project", "terma teardown --sign-out", "terma setup"} {
		if !strings.Contains(out, want) {
			t.Errorf("setup's error lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "open the Terma app") {
		t.Errorf("setup's error sends a CLI user to an app:\n%s", out)
	}
}

func TestSandboxSetupWithoutProviderCredentials(t *testing.T) {
	useFreshBuild(t)
	sb := New(t, Isolated)
	shim := filepath.Join(sb.Dir, "path", "terma")
	for _, f := range []string{filepath.Join(sb.ClaudeConfig, "settings.json"), filepath.Join(sb.CodexHome, "hooks.json")} {
		if data, err := os.ReadFile(f); err != nil || !strings.Contains(string(data), shim+"' hook --user") {
			t.Errorf("%s has no machine-wide hooks calling the recording shim: %v\n%s", f, err, data)
		}
	}
	if cfg, err := os.ReadFile(sb.gitConfigGlobal()); err == nil && strings.Contains(strings.ToLower(string(cfg)), "hookspath") {
		t.Errorf("setup wrote a hooks path into git's global config:\n%s", cfg)
	}
	for _, h := range []string{"prepare-commit-msg", "post-commit"} {
		if _, err := os.Stat(filepath.Join(sb.Repo, ".git", "hooks", h)); err == nil {
			t.Errorf("setup installed %s before any session was claimed", h)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(sb.ClaudeConfig, "settings.json")); !strings.Contains(string(data), "statusline") {
		t.Errorf("setup did not wrap the status line:\n%s", data)
	}
	sb.directClaude()
	sb.directCodex()
}
