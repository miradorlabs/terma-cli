package e2e

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// In the 0.3.x sunset patch, `terma setup` and `terma doctor` must refuse offline with the
// personal-orgs upgrade notice without installing hooks or emitting telemetry.
func TestSandboxSetupWithoutProviderCredentials(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "terma")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/terma")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}
	home := t.TempDir()
	env := []string{
		"HOME=" + home,
		"TERMA_CONFIG_DIR=" + filepath.Join(home, "config"),
		"TERMA_STATE_DIR=" + filepath.Join(home, "state"),
		"TERMA_ENV=dev",
	}
	for _, args := range [][]string{{"setup", "--yes", "--no-browser"}, {"doctor"}} {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("terma %v succeeded, want non-zero sunset exit\n%s", args, out)
		}
		if !strings.Contains(string(out), "upgrade to the latest terma CLI for personal orgs") {
			t.Errorf("terma %v output missing upgrade notice:\n%s", args, out)
		}
	}
}
