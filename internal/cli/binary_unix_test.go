//go:build unix

package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	termaOnce sync.Once
	termaPath string
	termaErr  error
)

func termaBinary(t *testing.T) string {
	t.Helper()
	termaOnce.Do(func() {
		dir, err := os.MkdirTemp("", "terma-e2e-bin")
		if err != nil {
			termaErr = err
			return
		}
		termaPath = filepath.Join(dir, "terma")
		out, err := exec.Command(
			"go", "build",
			"-ldflags", "-X github.com/miradorlabs/terma-cli/internal/account/auth.browserDisabled=1",
			"-o", termaPath,
			"github.com/miradorlabs/terma-cli/cmd/terma",
		).CombinedOutput()
		if err != nil {
			termaErr = fmt.Errorf("build terma: %w\n%s", err, out)
		}
	})
	if termaErr != nil {
		t.Fatal(termaErr)
	}
	return termaPath
}

func TestTermaBinaryNeverLaunchesBrowser(t *testing.T) {
	bin := termaBinary(t)
	fakeBin := t.TempDir()
	marker := filepath.Join(fakeBin, "launched")
	script := "#!/bin/sh\n: > \"$BROWSER_MARKER\"\n"
	for _, name := range []string{"open", "xdg-open"} {
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin,
		"setup", "-y", "--harness", "claude", "--insecure-storage",
		"--app-url", "https://app.example.invalid",
		"--auth-url", "https://auth.example.invalid",
		"--api-url", "https://api.example.invalid",
	)
	cmd.Env = []string{
		"HOME=" + home,
		"PATH=" + fakeBin + ":/usr/bin:/bin",
		"BROWSER_MARKER=" + marker,
		"TERMA_ENV=dev",
		"TERMA_CONFIG_DIR=" + filepath.Join(home, "config"),
		"TERMA_STATE_DIR=" + filepath.Join(home, "state"),
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var refused, waiting bool
	sc := bufio.NewScanner(stderrPipe)
	for sc.Scan() {
		if strings.Contains(sc.Text(), "browser launch disabled in tests") {
			refused = true
		}
		if strings.Contains(sc.Text(), "Waiting for authorization") {
			waiting = true
			cancel()
		}
	}
	_ = cmd.Wait()
	if !refused || !waiting {
		t.Fatalf("setup: launch disabled=%t, waiting for authorization=%t, scan error=%v", refused, waiting, sc.Err())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unexpected browser launcher marker: %v", err)
	}
}
