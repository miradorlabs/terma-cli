package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func asRelease(t *testing.T, version string) {
	t.Helper()
	original := testApp.version
	testApp.version = version
	t.Cleanup(func() { testApp.version = original })
	t.Setenv("CI", "")
	t.Setenv("TERMA_NO_UPDATE_CHECK", "")
}

func requireStale(t *testing.T, path string) {
	t.Helper()
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), `"exec terma hook statusline"`) {
		t.Fatalf("the stale status line was refreshed:\n%s", data)
	}
}

func TestPostUpdateRefreshesOncePerRelease(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	asRelease(t, "9.9.9")
	statusLine := plantStaleStatusLine(t)
	if out, err := runTerma(t, "post-update"); err != nil || out != "" {
		t.Fatalf("post-update before setup = %v, %q", err, out)
	}
	requireStale(t, statusLine)

	markReady(t, testApp.stateDir)
	if out, err := runTerma(t, "post-update"); err != nil || out != "" {
		t.Fatalf("post-update = %v, %q", err, out)
	}
	requireRefreshed(t, statusLine)
	if selfupdate.NeedsRefresh(testApp.stateDir, "9.9.9") {
		t.Fatal("post-update did not record the release")
	}

	statusLine = plantStaleStatusLine(t)
	if _, err := runTerma(t, "post-update"); err != nil {
		t.Fatal(err)
	}
	requireStale(t, statusLine)
}

func TestPostUpdateRespectsAnOptOut(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	asRelease(t, "9.9.8")
	t.Setenv("TERMA_NO_UPDATE_CHECK", "1")
	statusLine := plantStaleStatusLine(t)
	markReady(t, testApp.stateDir)
	if _, err := runTerma(t, "post-update"); err != nil {
		t.Fatal(err)
	}
	requireStale(t, statusLine)
}

func TestARelayStartRefreshesTheAgentConfigsOnce(t *testing.T) {
	gitRepo(t)
	sandboxMachine(t)
	asRelease(t, "9.9.7")
	statusLine := plantStaleStatusLine(t)
	dir := t.TempDir()
	log := daemon.NewLog(dir)
	defer log.Close()
	start := testApp.refreshHooksOnRelayStart(log)
	start(context.Background())
	requireRefreshed(t, statusLine)
	start(context.Background())
	data, err := os.ReadFile(filepath.Join(dir, daemon.LogFile))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "refreshed 1 agent config(s)"); n != 1 {
		t.Fatalf("the relay log says it refreshed %d times:\n%s", n, data)
	}
}
